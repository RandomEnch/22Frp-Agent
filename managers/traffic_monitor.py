#!/usr/bin/env python3
"""
流量监控模块
负责监控每个FRP进程的网络流量（上行和下行）
支持按时间范围查询流量数据
"""

import threading
import time
from collections import defaultdict
from datetime import datetime, timedelta
from typing import Dict, Any, Optional, List, Tuple

import psutil

from utils.logger import logger


class TrafficMonitor:
    """流量监控器"""
    
    def __init__(self, node_agent):
        self.node_agent = node_agent
        self.running = False
        self.thread = None
        
        # 存储每个进程的流量历史数据
        # 格式: {tunnel_id: [(timestamp, upload_bytes, download_bytes), ...]}
        self.traffic_history: Dict[str, List[Tuple[float, int, int]]] = defaultdict(list)
        
        # 存储每个进程的上次采样数据（用于计算增量）
        # 格式: {tunnel_id: (timestamp, upload_bytes, download_bytes)}
        self.last_samples: Dict[str, Tuple[float, int, int]] = {}
        
        # 锁，保护共享数据
        self.lock = threading.Lock()
        
        # 历史数据保留时间（秒），默认保留7天
        self.retention_seconds = 7 * 24 * 60 * 60
        
        logger.info("流量监控器初始化完成")
    
    def start(self):
        """启动流量监控线程"""
        if self.running:
            logger.warning("流量监控线程已在运行")
            return
        
        self.running = True
        self.thread = threading.Thread(target=self._monitor_loop, daemon=True)
        self.thread.start()
        logger.info("流量监控线程已启动")
    
    def stop(self):
        """停止流量监控线程"""
        if not self.running:
            return
        
        self.running = False
        if self.thread and self.thread.is_alive():
            self.thread.join(timeout=5)
        logger.info("流量监控线程已停止")
    
    def _monitor_loop(self):
        """监控循环，定期收集每个进程的流量数据"""
        logger.info("开始流量监控循环")
        
        # 存储系统级别的上次网络统计
        last_system_upload = 0
        last_system_download = 0
        last_system_time = time.time()
        
        while self.running:
            try:
                current_time = time.time()
                
                # 获取系统级别的网络统计
                try:
                    system_net_io = psutil.net_io_counters()
                    system_upload = system_net_io.bytes_sent
                    system_download = system_net_io.bytes_recv
                except Exception as e:
                    logger.debug(f"获取系统网络统计失败: {e}")
                    time.sleep(10)
                    continue
                
                # 计算系统总流量增量
                time_diff = current_time - last_system_time
                if time_diff > 0 and last_system_time > 0:
                    system_upload_diff = system_upload - last_system_upload if system_upload >= last_system_upload else 0
                    system_download_diff = system_download - last_system_download if system_download >= last_system_download else 0
                else:
                    system_upload_diff = 0
                    system_download_diff = 0
                
                # 计算所有frp进程的总连接数
                total_connections = 0
                tunnel_connections = {}
                
                # 遍历所有正在运行的frp进程
                for tunnel_id, process in list(self.node_agent.running_processes.items()):
                    try:
                        # 检查进程是否还在运行
                        if process.poll() is not None:
                            # 进程已停止，清理其历史数据
                            with self.lock:
                                if tunnel_id in self.traffic_history:
                                    del self.traffic_history[tunnel_id]
                                if tunnel_id in self.last_samples:
                                    del self.last_samples[tunnel_id]
                            continue
                        
                        # 获取进程对象
                        process_obj = None
                        if hasattr(process, 'process'):
                            # ProcessWrapper对象
                            process_obj = process.process
                        elif hasattr(process, 'pid'):
                            # subprocess.Popen对象
                            try:
                                process_obj = psutil.Process(process.pid)
                            except (psutil.NoSuchProcess, psutil.AccessDenied):
                                continue
                        
                        if not process_obj:
                            continue
                        
                        # 获取进程的网络连接数（ESTABLISHED状态的连接）
                        try:
                            connections = process_obj.connections(kind='inet')
                            # 只统计ESTABLISHED状态的连接
                            established_connections = [
                                conn for conn in connections 
                                if conn.status == 'ESTABLISHED'
                            ]
                            connection_count = len(established_connections)
                            tunnel_connections[tunnel_id] = connection_count
                            total_connections += connection_count
                        except (psutil.NoSuchProcess, psutil.AccessDenied, AttributeError):
                            tunnel_connections[tunnel_id] = 0
                        
                    except Exception as e:
                        logger.debug(f"处理进程 {tunnel_id} 时出错: {e}")
                        continue
                
                # 根据连接数比例分配系统流量到各个进程
                # 这是一个估算方法，实际流量需要使用系统级别的监控工具
                with self.lock:
                    for tunnel_id, connection_count in tunnel_connections.items():
                        if total_connections > 0:
                            # 按连接数比例分配流量
                            upload_bytes = int(system_upload_diff * connection_count / total_connections)
                            download_bytes = int(system_download_diff * connection_count / total_connections)
                        else:
                            upload_bytes = 0
                            download_bytes = 0
                        
                        # 记录流量数据
                        if upload_bytes > 0 or download_bytes > 0:
                            self.traffic_history[tunnel_id].append((
                                current_time,
                                upload_bytes,
                                download_bytes
                            ))
                        
                        # 清理过期数据
                        self._cleanup_old_data(tunnel_id)
                
                # 更新系统统计
                last_system_upload = system_upload
                last_system_download = system_download
                last_system_time = current_time
                
                # 每10秒采集一次
                time.sleep(10)
                
            except Exception as e:
                logger.error(f"流量监控循环异常: {e}")
                time.sleep(10)
        
        logger.info("流量监控循环结束")
    
    def _cleanup_old_data(self, tunnel_id: str):
        """清理过期的历史数据"""
        current_time = time.time()
        cutoff_time = current_time - self.retention_seconds
        
        history = self.traffic_history[tunnel_id]
        # 保留最近的数据，删除过期的
        self.traffic_history[tunnel_id] = [
            (ts, upload, download) 
            for ts, upload, download in history 
            if ts >= cutoff_time
        ]
    
    
    def _calculate_tunnel_traffic(
        self,
        tunnel_id: str,
        history: List[Tuple[float, int, int]],
        start_time: Optional[datetime] = None,
        end_time: Optional[datetime] = None
    ) -> Dict[str, Any]:
        """计算指定隧道的流量数据（内部方法，不获取锁）
        
        Args:
            tunnel_id: 隧道ID
            history: 流量历史数据
            start_time: 开始时间（可选）
            end_time: 结束时间（可选）
        
        Returns:
            包含流量数据的字典
        """
        # 如果没有指定时间范围，返回所有数据
        if start_time is None and end_time is None:
            filtered_history = history
        else:
            start_ts = start_time.timestamp() if start_time else 0
            end_ts = end_time.timestamp() if end_time else time.time()
            
            filtered_history = [
                (ts, upload, download)
                for ts, upload, download in history
                if start_ts <= ts <= end_ts
            ]
        
        # 计算总流量
        total_upload = sum(upload for _, upload, _ in filtered_history)
        total_download = sum(download for _, _, download in filtered_history)
        
        return {
            "tunnel_id": tunnel_id,
            "upload_bytes": total_upload,
            "download_bytes": total_download,
            "upload_mb": round(total_upload / (1024 * 1024), 2),
            "download_mb": round(total_download / (1024 * 1024), 2),
            "total_bytes": total_upload + total_download,
            "total_mb": round((total_upload + total_download) / (1024 * 1024), 2),
            "start_time": start_time.isoformat() if start_time else None,
            "end_time": end_time.isoformat() if end_time else None,
            "data_points": len(filtered_history)
        }
    
    def get_tunnel_traffic(
        self, 
        tunnel_id: str, 
        start_time: Optional[datetime] = None,
        end_time: Optional[datetime] = None
    ) -> Dict[str, Any]:
        """获取指定隧道的流量数据
        
        Args:
            tunnel_id: 隧道ID
            start_time: 开始时间（可选）
            end_time: 结束时间（可选）
        
        Returns:
            包含流量数据的字典
        """
        with self.lock:
            if tunnel_id not in self.traffic_history:
                return {
                    "tunnel_id": tunnel_id,
                    "upload_bytes": 0,
                    "download_bytes": 0,
                    "upload_mb": 0.0,
                    "download_mb": 0.0,
                    "total_bytes": 0,
                    "total_mb": 0.0,
                    "start_time": start_time.isoformat() if start_time else None,
                    "end_time": end_time.isoformat() if end_time else None,
                    "data_points": 0
                }
            
            history = self.traffic_history[tunnel_id]
            return self._calculate_tunnel_traffic(tunnel_id, history, start_time, end_time)
    
    def get_all_tunnels_traffic(
        self,
        start_time: Optional[datetime] = None,
        end_time: Optional[datetime] = None
    ) -> Dict[str, Any]:
        """获取所有隧道的流量总和
        
        Args:
            start_time: 开始时间（可选）
            end_time: 结束时间（可选）
        
        Returns:
            包含所有隧道流量总和的字典
        """
        with self.lock:
            total_upload = 0
            total_download = 0
            tunnel_details = []
            
            # 获取所有隧道的流量（在同一个锁内处理，避免重复获取锁）
            for tunnel_id, history in self.traffic_history.items():
                tunnel_traffic = self._calculate_tunnel_traffic(tunnel_id, history, start_time, end_time)
                total_upload += tunnel_traffic["upload_bytes"]
                total_download += tunnel_traffic["download_bytes"]
                tunnel_details.append(tunnel_traffic)
            
            return {
                "total_upload_bytes": total_upload,
                "total_download_bytes": total_download,
                "total_upload_mb": round(total_upload / (1024 * 1024), 2),
                "total_download_mb": round(total_download / (1024 * 1024), 2),
                "total_bytes": total_upload + total_download,
                "total_mb": round((total_upload + total_download) / (1024 * 1024), 2),
                "start_time": start_time.isoformat() if start_time else None,
                "end_time": end_time.isoformat() if end_time else None,
                "tunnel_count": len(tunnel_details),
                "tunnels": tunnel_details
            }
