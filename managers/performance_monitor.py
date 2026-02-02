#!/usr/bin/env python3
"""
性能监控模块
负责系统资源监控，包括CPU、内存、网络等指标
"""

import queue
import threading
import time
from collections import deque
from datetime import datetime
from typing import Dict, Any, Optional

import psutil

from utils.logger import logger
from utils.config import config


class PerformanceMonitor:
    """性能监控线程类"""
    
    def __init__(self, node_agent):
        self.node_agent = node_agent
        self.running = False
        self.thread = None
        self.data_queue = queue.Queue(maxsize=100)
        
        # 性能数据存储
        self.cpu_history = deque(maxlen=60)  # 保存60次采样，约1分钟
        self.memory_history = deque(maxlen=60)
        self.network_history = deque(maxlen=10)  # 保存10次网络采样用于计算速度
        
        # 当前性能数据
        self.current_stats = {
            "cpu_usage": 0.0,
            "cpu_avg_1min": 0.0,
            "memory_usage": 0.0,
            "memory_used_gb": 0.0,
            "memory_total_gb": 0.0,
            "network_upload_speed": 0.0,
            "network_download_speed": 0.0,
            "upload_total": 0,
            "download_total": 0,
            "last_update": None
        }
        
        logger.info("性能监控器初始化完成")
    
    def start(self):
        """启动性能监控线程"""
        if self.running:
            logger.warning("性能监控线程已在运行")
            return
        
        self.running = True
        self.thread = threading.Thread(target=self._monitor_loop, daemon=True)
        self.thread.start()
        logger.info("性能监控线程已启动")
    
    def stop(self):
        """停止性能监控线程"""
        if not self.running:
            return
        
        self.running = False
        if self.thread and self.thread.is_alive():
            self.thread.join(timeout=5)
        logger.info("性能监控线程已停止")
    
    def _monitor_loop(self):
        """监控循环"""
        logger.info("开始性能监控循环")
        
        while self.running:
            try:
                # 获取CPU使用率
                cpu_percent = psutil.cpu_percent(interval=1)
                self.cpu_history.append(cpu_percent)
                
                # 获取内存信息
                memory = psutil.virtual_memory()
                self.memory_history.append(memory.percent)
                memory_used_gb = memory.used / (1024**3)
                memory_total_gb = memory.total / (1024**3)
                
                # 获取网络IO统计
                net_io = psutil.net_io_counters()
                current_time = time.time()
                
                # 计算网络速度（如果有历史数据）
                upload_speed = 0.0
                download_speed = 0.0
                
                if self.network_history:
                    last_sample = self.network_history[-1]
                    time_diff = current_time - last_sample['timestamp']
                    
                    if time_diff > 0:
                        upload_diff = net_io.bytes_sent - last_sample['bytes_sent']
                        download_diff = net_io.bytes_recv - last_sample['bytes_recv']
                        
                        upload_speed = upload_diff / time_diff  # bytes per second
                        download_speed = download_diff / time_diff
                
                # 保存网络历史数据
                self.network_history.append({
                    'timestamp': current_time,
                    'bytes_sent': net_io.bytes_sent,
                    'bytes_recv': net_io.bytes_recv
                })
                
                # 计算CPU平均值
                cpu_avg_1min = sum(self.cpu_history) / len(self.cpu_history) if self.cpu_history else 0.0
                
                # 更新当前统计数据
                self.current_stats.update({
                    "cpu_usage": cpu_percent,
                    "cpu_avg_1min": cpu_avg_1min,
                    "memory_usage": memory.percent,
                    "memory_used_gb": memory_used_gb,
                    "memory_total_gb": memory_total_gb,
                    "network_upload_speed": upload_speed,
                    "network_download_speed": download_speed,
                    "upload_total": net_io.bytes_sent,
                    "download_total": net_io.bytes_recv,
                    "last_update": datetime.now()
                })
                
                # 每10秒记录一次详细日志
                if len(self.cpu_history) % 10 == 0:
                    logger.debug(f"性能监控: CPU={cpu_percent:.1f}% (1分钟平均={cpu_avg_1min:.1f}%), "
                               f"内存={memory.percent:.1f}%, "
                               f"上传速度={self._format_speed(upload_speed)}, "
                               f"下载速度={self._format_speed(download_speed)}")
                
            except Exception as e:
                logger.error(f"性能监控异常: {e}")
                time.sleep(5)  # 出错时等待5秒再重试
        
        logger.info("性能监控循环结束")
    
    def _format_speed(self, bytes_per_second: float) -> str:
        """格式化网络速度"""
        if bytes_per_second < 1024:
            return f"{bytes_per_second:.1f} B/s"
        elif bytes_per_second < 1024 * 1024:
            return f"{bytes_per_second / 1024:.1f} KB/s"
        elif bytes_per_second < 1024 * 1024 * 1024:
            return f"{bytes_per_second / (1024 * 1024):.1f} MB/s"
        else:
            return f"{bytes_per_second / (1024 * 1024 * 1024):.1f} GB/s"
    
    def _format_bytes(self, bytes_value: int) -> str:
        """格式化字节为可读格式"""
        for unit in ['B', 'KB', 'MB', 'GB', 'TB']:
            if bytes_value < 1024.0:
                return f"{bytes_value:.2f}{unit}"
            bytes_value /= 1024.0
        return f"{bytes_value:.2f}PB"
    
    def _get_bandwidth_usage(self) -> float:
        """计算带宽占用率：已用带宽/总带宽（只计算正在使用的frpc进程，只创建没连接的不算）"""
        try:
            used_bandwidth = 0  # 已用带宽（MB）
            total_bandwidth = 0  # 总带宽（MB）
            
            # 遍历所有正在运行的frps进程
            for tunnel_id, process in self.node_agent.running_processes.items():
                try:
                    # 检查进程是否还在运行
                    if process.poll() is not None:
                        continue
                    
                    # 获取进程的网络连接信息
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
                    
                    # 检查进程是否有活跃的网络连接（ESTABLISHED状态）
                    # 只创建但没连接的不算，必须有ESTABLISHED状态的连接才算正在使用
                    has_active_connection = False
                    try:
                        connections = process_obj.connections(kind='inet')
                        for conn in connections:
                            # 检查是否有ESTABLISHED状态的连接（表示有frpc客户端连接）
                            # LISTEN状态不算，只有ESTABLISHED才算正在使用
                            if conn.status == 'ESTABLISHED':
                                has_active_connection = True
                                break
                    except (psutil.NoSuchProcess, psutil.AccessDenied):
                        # 进程可能已结束或无法访问
                        continue
                    except Exception as e:
                        logger.debug(f"获取进程 {tunnel_id} 连接信息时出错: {e}")
                        continue
                    
                    # 获取隧道信息中的带宽限制
                    tunnel_info = self.node_agent.tunnel_info.get(tunnel_id, {})
                    band_mbps = tunnel_info.get('band', 0)
                    
                    # 将带宽从MB转换为数值（如果band是字符串，需要解析）
                    if isinstance(band_mbps, str):
                        # 尝试从字符串中提取数字
                        try:
                            band_mbps = float(band_mbps.replace('MB', '').replace('Mbps', '').strip())
                        except ValueError:
                            band_mbps = 0
                    elif not isinstance(band_mbps, (int, float)):
                        band_mbps = 0
                    
                    # 累加总带宽（所有已创建的隧道）
                    total_bandwidth += band_mbps
                    
                    # 只累加有活跃连接的进程的带宽
                    if has_active_connection:
                        used_bandwidth += band_mbps
                    
                except Exception as e:
                    logger.debug(f"检查隧道 {tunnel_id} 带宽时出错: {e}")
                    continue
            
            # 计算占用率
            if total_bandwidth > 0:
                usage_percent = (used_bandwidth / total_bandwidth) * 100
            else:
                usage_percent = 0.0
            
            return usage_percent
            
        except Exception as e:
            logger.error(f"计算带宽占用率异常: {e}")
            return 0.0
    
    def _get_port_usage(self) -> float:
        """计算端口占用率（保留此方法以兼容旧代码，但实际使用带宽占用率）"""
        return self._get_bandwidth_usage()
    
    def get_current_stats(self) -> Optional[Dict[str, Any]]:
        """获取当前性能统计数据"""
        if not self.current_stats["last_update"]:
            return None
        
        # 计算系统启动时间
        try:
            boot_time = datetime.fromtimestamp(psutil.boot_time())
            current_time = datetime.now()
            uptime = current_time - boot_time
            uptime_str = f"{uptime.days}天{uptime.seconds//3600}小时{(uptime.seconds%3600)//60}分钟"
        except Exception:
            uptime_str = "计算中"
        
        # 计算带宽占用率
        bandwidth_usage = self._get_bandwidth_usage()
        
        return {
            "usage": f"{bandwidth_usage:.1f}%",
            "cpu_usage": f"{self.current_stats['cpu_usage']:.1f}%",
            "cpu_avg_1min": f"{self.current_stats['cpu_avg_1min']:.1f}%",
            "memory_used": f"{self.current_stats['memory_used_gb']:.2f}GB",
            "memory_total": f"{self.current_stats['memory_total_gb']:.2f}GB",
            "memory_usage": f"{self.current_stats['memory_usage']:.1f}%",
            "network_upload_speed": self._format_speed(self.current_stats['network_upload_speed']),
            "network_download_speed": self._format_speed(self.current_stats['network_download_speed']),
            "upload_total": self._format_bytes(self.current_stats['upload_total']),
            "download_total": self._format_bytes(self.current_stats['download_total']),
            "uptime": uptime_str,
            "active_tunnels": len(self.node_agent.running_processes),
            "node_id": config.NODE_ID,
            "timestamp": int(time.time()),
            "samples_count": len(self.cpu_history)
        }
    
    def get_fallback_stats(self) -> Dict[str, Any]:
        """获取降级模式的性能统计数据（当监控线程未就绪时使用）"""
        try:
            # 获取CPU使用率
            cpu_percent = psutil.cpu_percent(interval=1)
            
            # 获取内存信息
            memory = psutil.virtual_memory()
            memory_used_gb = memory.used / (1024**3)
            memory_total_gb = memory.total / (1024**3)
            
            # 获取网络IO统计
            net_io = psutil.net_io_counters()
            
            # 获取系统启动时间
            boot_time = datetime.fromtimestamp(psutil.boot_time())
            current_time = datetime.now()
            uptime = current_time - boot_time
            uptime_str = f"{uptime.days}天{uptime.seconds//3600}小时{(uptime.seconds%3600)//60}分钟"
            
            # 获取活跃隧道数量
            active_tunnels = len(self.node_agent.running_processes)
            
            # 计算带宽占用率
            bandwidth_usage = self._get_bandwidth_usage()
            
            return {
                "usage": f"{bandwidth_usage:.1f}%",
                "upload_total": self._format_bytes(net_io.bytes_sent),
                "download_total": self._format_bytes(net_io.bytes_recv),
                "cpu_usage": f"{cpu_percent:.1f}%",
                "cpu_avg_1min": f"{cpu_percent:.1f}%",  # 降级模式下使用当前值
                "memory_used": f"{memory_used_gb:.2f}GB",
                "memory_total": f"{memory_total_gb:.2f}GB",
                "memory_usage": f"{memory.percent:.1f}%",
                "network_upload_speed": "监控启动中",
                "network_download_speed": "监控启动中",
                "uptime": uptime_str,  # 系统在线时间
                "active_tunnels": active_tunnels,
                "node_id": config.NODE_ID,
                "timestamp": current_time.isoformat(),
                "samples_count": 0,
                "mode": "fallback"
            }
            
        except Exception as e:
            logger.error(f"获取降级性能统计异常: {e}")
            return {
                "usage": "N/A",
                "upload_total": "N/A",
                "download_total": "N/A",
                "cpu_usage": "N/A",
                "cpu_avg_1min": "N/A",
                "memory_used": "N/A", 
                "memory_total": "N/A",
                "memory_usage": "N/A",
                "network_upload_speed": "N/A",
                "network_download_speed": "N/A",
                "uptime": "N/A",
                "active_tunnels": 0,
                "node_id": config.NODE_ID,
                "timestamp": datetime.now().isoformat(),
                "samples_count": 0,
                "error": str(e)
            } 