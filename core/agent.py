#!/usr/bin/env python3
"""
FRP子节点代理核心业务逻辑
负责FRP进程的管理和隧道的创建、停止等操作
"""

from datetime import datetime
from pathlib import Path
from typing import Dict, Any, Union

import subprocess
from fastapi import HTTPException

from utils.config import config
from utils.logger import logger
from utils.schemas import TunnelCreateRequest, TunnelStopRequest, TunnelStatusRequest, TrafficQueryRequest
from managers.performance_monitor import PerformanceMonitor
from managers.tunnel_state import TunnelStateManager
from managers.process_manager import ProcessManager, ProcessWrapper
from managers.port_manager import PortManager
from managers.frp_manager import FRPManager
from managers.traffic_monitor import TrafficMonitor


class NodeAgent:
    """子节点代理核心类"""
    
    def __init__(self):
        # 验证配置
        config.validate()
        
        self.running_processes: Dict[str, Union[subprocess.Popen, ProcessWrapper]] = {}
        self.tunnel_info: Dict[str, Dict[str, Any]] = {}
        
        # 初始化各个管理器
        self.state_manager = TunnelStateManager(self.running_processes, self.tunnel_info)
        self.process_manager = ProcessManager(self.running_processes, self.tunnel_info)
        self.port_manager = PortManager(self.running_processes, self.tunnel_info)
        self.frp_manager = FRPManager(self.running_processes, self.tunnel_info)
        
        # 初始化性能监控器
        self.performance_monitor = PerformanceMonitor(self)
        
        # 初始化流量监控器
        self.traffic_monitor = TrafficMonitor(self)
        
        # 检查FRP源文件
        self.frp_manager.check_frp_source()
        
        # 恢复之前的隧道状态
        self.state_manager.restore_tunnel_states(
            self.process_manager.is_process_running,
            self.process_manager.create_process_wrapper
        )
        
        # 扫描并管理现有的frps进程
        self.process_manager.scan_and_manage_frps_processes()
        
        # 清理真正的孤儿进程
        self.process_manager.cleanup_orphan_processes()
        
        logger.info(f"子节点代理启动 - 节点ID: {config.NODE_ID}")
        
        # 启动性能监控
        self.performance_monitor.start()
        
        # 启动流量监控
        self.traffic_monitor.start()
    
    def _save_tunnel_state(self):
        """保存隧道状态到文件"""
        self.state_manager.save_tunnel_state()
    
    def _restore_tunnel_states(self):
        """从文件恢复隧道状态"""
        self.state_manager.restore_tunnel_states(
            self.process_manager.is_process_running,
            self.process_manager.create_process_wrapper
        )
    
    def _is_process_running(self, pid: int) -> bool:
        """检查进程是否正在运行"""
        return self.process_manager.is_process_running(pid)
    
    def _create_process_wrapper(self, psutil_process):
        """创建兼容subprocess.Popen的进程包装器"""
        return self.process_manager.create_process_wrapper(psutil_process)
    
    def _scan_and_manage_frps_processes(self):
        """扫描系统中的frps进程，将属于当前程序的进程加入管理"""
        self.process_manager.scan_and_manage_frps_processes()
    
    def _is_managed_frps_process(self, proc, cmdline, cwd):
        """判断frps进程是否属于当前程序管理"""
        return self.process_manager.is_managed_frps_process(proc, cmdline, cwd)
    
    def _extract_tunnel_id_from_process(self, proc, cmdline, cwd):
        """从进程信息中提取隧道ID"""
        return self.process_manager.extract_tunnel_id_from_process(proc, cmdline, cwd)
    
    def _recover_tunnel_info_from_instance(self, tunnel_id, pid):
        """从实例目录恢复隧道信息"""
        self.process_manager.recover_tunnel_info_from_instance(tunnel_id, pid)
    
    def _cleanup_orphan_processes(self):
        """清理真正的孤儿进程（只清理不属于当前程序管理的FRP进程）"""
        self.process_manager.cleanup_orphan_processes()
    
    def _check_frp_source(self):
        """检查FRP源文件是否存在"""
        self.frp_manager.check_frp_source()
    
    def _find_available_port_range(self, port_count: int = 10):
        """自动查找可用的端口范围"""
        return self.port_manager.find_available_port_range(port_count)
    
    def _check_port_conflict(self, new_port_start: int, new_port_end: int, exclude_tunnel_id: str = None):
        """检查端口范围是否与其他已存在的隧道冲突"""
        return self.port_manager.check_port_conflict(new_port_start, new_port_end, exclude_tunnel_id)
    
    def _generate_frp_config(self, port_start: int, port_end: int, token: str, band: int, tunnel_id: str) -> str:
        """生成FRP配置文件内容"""
        return self.frp_manager.generate_frp_config(port_start, port_end, token, band, tunnel_id)
    
    def _copy_frp_files(self, tunnel_id: str):
        """复制FRP文件到实例目录"""
        return self.frp_manager.copy_frp_files(tunnel_id)
    
    def _start_frp_process(self, tunnel_id: str, instance_dir):
        """启动FRP进程（分离模式，确保进程独立运行）"""
        return self.frp_manager.start_frp_process(tunnel_id, instance_dir)
    
    def _stop_frp_process(self, tunnel_id: str):
        """停止FRP进程"""
        return self.frp_manager.stop_frp_process(tunnel_id)
    
    async def create_tunnel(self, request: TunnelCreateRequest) -> Dict[str, Any]:
        """创建隧道"""
        tunnel_id = request.tunnel_id
        
        # 检查是否已经存在
        if tunnel_id in self.running_processes:
            raise HTTPException(
                status_code=400, 
                detail=f"隧道 {tunnel_id} 已经存在"
            )
        
        # 处理端口分配：如果端口为空，则自动分配
        if request.port_start is None and request.port_end is None:
            # 两个端口都为空，自动分配端口（默认10个连续端口）
            port_start, port_end = self._find_available_port_range(port_count=10)
            logger.info(f"自动分配端口范围: {port_start}-{port_end}")
        elif request.port_start is not None and request.port_end is not None:
            # 两个端口都提供了，使用指定的端口
            port_start = request.port_start
            port_end = request.port_end
        else:
            # 只提供了一个端口，这是无效的
            raise HTTPException(
                status_code=400,
                detail="端口范围必须同时提供 port_start 和 port_end，或者两者都为空以自动分配"
            )
        
        # 验证端口范围是否在允许范围内
        if port_start < config.PORT_RANGE_START or port_end > config.PORT_RANGE_END:
            raise HTTPException(
                status_code=400,
                detail=f"端口范围 {port_start}-{port_end} 超出允许范围 {config.PORT_RANGE_START}-{config.PORT_RANGE_END}"
            )
        
        if port_start > port_end:
            raise HTTPException(
                status_code=400,
                detail=f"起始端口({port_start})不能大于结束端口({port_end})"
            )
        
        # 检查端口范围是否与其他已存在的隧道冲突
        has_conflict, conflict_msg = self._check_port_conflict(port_start, port_end)
        if has_conflict:
            raise HTTPException(
                status_code=400,
                detail=f"端口范围冲突: {conflict_msg}"
            )
        
        try:
            # 1. 复制FRP文件
            instance_dir = self._copy_frp_files(tunnel_id)
            
            # 2. 生成配置文件（使用实际分配的端口）
            config_content = self._generate_frp_config(
                port_start=port_start,
                port_end=port_end,
                token=request.token,
                band=request.band,
                tunnel_id=tunnel_id
            )
            config_file = instance_dir / "frps.ini"
            config_file.write_text(config_content, encoding='utf-8')
            
            # 3. 启动FRP进程
            process = self._start_frp_process(tunnel_id, instance_dir)
            
            # 4. 记录信息（使用实际分配的端口）
            self.running_processes[tunnel_id] = process
            self.tunnel_info[tunnel_id] = {
                "tunnel_id": tunnel_id,
                "number": request.number,
                "token": request.token,
                "port_start": port_start,
                "port_end": port_end,
                "band": request.band,
                "is_port_range": port_end > port_start,
                "created_at": datetime.now().isoformat(),
                "instance_dir": str(instance_dir),
                "pid": process.pid
            }
            
            logger.info(f"隧道创建成功 - ID: {tunnel_id}, 编号: {request.number}, 端口范围: {port_start}-{port_end}")
            
            # 保存隧道状态到文件
            self._save_tunnel_state()
            
            # 端口显示优化
            port_display = f"{port_start}-{port_end}" if port_end != port_start else str(port_start)
            
            return {
                "tunnel_id": tunnel_id,
                "status": "running",
                "pid": process.pid,
                "port_range": port_display,
                "is_port_range": port_end > port_start
            }
            
        except Exception as e:
            # 清理失败的创建
            if tunnel_id in self.running_processes:
                self._stop_frp_process(tunnel_id)
            
            logger.error(f"创建隧道失败: {e}")
            raise HTTPException(status_code=500, detail=f"创建隧道失败: {str(e)}")
    
    async def stop_tunnel(self, request: TunnelStopRequest) -> Dict[str, Any]:
        """停止隧道"""
        tunnel_id = request.tunnel_id
        
        if tunnel_id not in self.running_processes:
            raise HTTPException(
                status_code=404,
                detail=f"隧道 {tunnel_id} 不存在"
            )
        
        success = self._stop_frp_process(tunnel_id)
        
        if success:
            # 保存隧道状态
            self._save_tunnel_state()
            logger.info(f"隧道停止成功 - ID: {tunnel_id}")
            return {"tunnel_id": tunnel_id, "status": "stopped"}
        else:
            raise HTTPException(status_code=500, detail=f"停止隧道失败")
    
    async def get_tunnel_status(self, request: TunnelStatusRequest) -> Dict[str, Any]:
        """获取隧道状态"""
        if request.tunnel_id:
            # 查询特定隧道
            tunnel_id = request.tunnel_id
            if tunnel_id not in self.running_processes:
                raise HTTPException(
                    status_code=404,
                    detail=f"隧道 {tunnel_id} 不存在"
                )
            
            process = self.running_processes[tunnel_id]
            info = self.tunnel_info[tunnel_id]
            
            # 增强信息显示
            port_start = info.get('port_start')
            port_end = info.get('port_end')
            port_display = f"{port_start}-{port_end}" if port_end != port_start else str(port_start)
            
            return {
                "tunnel_id": tunnel_id,
                "status": "running" if process.poll() is None else "stopped",
                "pid": process.pid,
                "port_range": port_display,
                "is_port_range": info.get("is_port_range", False),
                "info": info
            }
        else:
            # 查询所有隧道
            tunnels = []
            for tunnel_id, process in self.running_processes.items():
                info = self.tunnel_info.get(tunnel_id, {})
                port_start = info.get('port_start')
                port_end = info.get('port_end')
                port_display = f"{port_start}-{port_end}" if port_end != port_start else str(port_start)
                
                tunnels.append({
                    "tunnel_id": tunnel_id,
                    "status": "running" if process.poll() is None else "stopped", 
                    "pid": process.pid,
                    "number": info.get("number"),
                    "port_range": port_display,
                    "is_port_range": info.get("is_port_range", False),
                    "created_at": info.get("created_at")
                })
            
            return {
                "node_id": config.NODE_ID,
                "total": len(tunnels),
                "tunnels": tunnels
            }
    
    async def get_online_tunnel_numbers(self) -> Dict[str, Any]:
        """获取在线隧道的编号信息（用于主插件快速查询隧道数量）"""
        try:
            online_tunnels = []
            active_count = 0
            
            for tunnel_id, process in self.running_processes.items():
                info = self.tunnel_info.get(tunnel_id, {})
                
                # 检查进程是否真正在线
                is_running = process.poll() is None
                if is_running:
                    active_count += 1
                    
                    # 提取关键信息
                    port_start = info.get('port_start')
                    port_end = info.get('port_end')
                    port_display = f"{port_start}-{port_end}" if port_end != port_start else str(port_start)
                    
                    online_tunnels.append({
                        "tunnel_id": tunnel_id,
                        "number": info.get("number", "unknown"),
                        "port_range": port_display,
                        "is_port_range": info.get("is_port_range", False),
                        "created_at": info.get("created_at", "unknown")
                    })
            
            return {
                "node_id": config.NODE_ID,
                "online_count": active_count,
                "total_managed": len(self.running_processes),
                "tunnels": online_tunnels,
                "timestamp": datetime.now().isoformat()
            }
            
        except Exception as e:
            logger.error(f"获取在线隧道编号信息异常: {e}")
            return {
                "node_id": config.NODE_ID,
                "online_count": 0,
                "total_managed": 0,
                "tunnels": [],
                "timestamp": datetime.now().isoformat(),
                "error": str(e)
            }
    
    async def get_node_status(self) -> Dict[str, Any]:
        """获取节点系统状态信息"""
        try:
            # 尝试从性能监控器获取数据
            monitor_stats = self.performance_monitor.get_current_stats()
            
            if monitor_stats:
                # 使用性能监控线程的数据
                return monitor_stats
            else:
                # 降级为直接获取数据（监控线程未就绪）
                logger.warning("性能监控线程数据未就绪，使用降级模式")
                return self.performance_monitor.get_fallback_stats()
            
        except Exception as e:
            logger.error(f"获取节点状态异常: {e}")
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
    
    async def get_tunnel_traffic(self, request: TrafficQueryRequest) -> Dict[str, Any]:
        """获取隧道流量数据
        
        Args:
            request: 流量查询请求
        
        Returns:
            包含流量数据的字典
        """
        from datetime import datetime
        
        # 解析时间参数
        start_time = None
        end_time = None
        
        if request.start_time:
            try:
                start_time = datetime.fromisoformat(request.start_time.replace('Z', '+00:00'))
            except ValueError:
                raise HTTPException(status_code=400, detail="开始时间格式错误，请使用ISO格式")
        
        if request.end_time:
            try:
                end_time = datetime.fromisoformat(request.end_time.replace('Z', '+00:00'))
            except ValueError:
                raise HTTPException(status_code=400, detail="结束时间格式错误，请使用ISO格式")
        
        # 查询流量数据
        if request.tunnel_id:
            # 查询单个隧道的流量
            if request.tunnel_id not in self.running_processes:
                raise HTTPException(
                    status_code=404,
                    detail=f"隧道 {request.tunnel_id} 不存在"
                )
            
            return self.traffic_monitor.get_tunnel_traffic(
                request.tunnel_id,
                start_time,
                end_time
            )
        else:
            # 查询所有隧道的流量总和
            return self.traffic_monitor.get_all_tunnels_traffic(
                start_time,
                end_time
            )
    
    def cleanup_on_shutdown(self, force_stop_tunnels: bool = False):
        """服务关闭时清理资源
        
        Args:
            force_stop_tunnels: 是否强制停止所有隧道进程，默认False（保持隧道运行）
        """
        logger.info("开始清理子节点资源...")
        
        # 停止性能监控线程
        self.performance_monitor.stop()
        
        # 停止流量监控线程
        self.traffic_monitor.stop()
        
        if force_stop_tunnels:
            # 强制模式：停止所有隧道进程
            logger.warning("强制模式：将停止所有隧道进程")
            for tunnel_id in list(self.running_processes.keys()):
                self._stop_frp_process(tunnel_id)
        else:
            # 正常模式：保持隧道运行，只保存状态
            logger.info("正常关闭：保持隧道进程运行，仅保存状态")
            # 保存当前隧道状态
            self._save_tunnel_state()
        
        logger.info("子节点资源清理完成")
