#!/usr/bin/env python3
"""
隧道状态管理模块
负责隧道状态的保存和恢复
"""

import json
import shutil
from datetime import datetime
from pathlib import Path
from typing import Dict, Any

import psutil

from utils.config import config
from utils.logger import logger


class TunnelStateManager:
    """隧道状态管理器"""
    
    def __init__(self, running_processes: Dict, tunnel_info: Dict):
        self.running_processes = running_processes
        self.tunnel_info = tunnel_info
        self.state_file = config.FRP_WORK_DIR / "tunnel_state.json"
    
    def save_tunnel_state(self):
        """保存隧道状态到文件"""
        try:
            state_data = {
                "timestamp": datetime.now().isoformat(),
                "node_id": config.NODE_ID,
                "tunnels": {}
            }
            
            # 保存所有隧道信息
            for tunnel_id, info in self.tunnel_info.items():
                state_data["tunnels"][tunnel_id] = {
                    **info,
                    "pid": info.get("pid"),
                    "status": "running" if tunnel_id in self.running_processes else "stopped"
                }
            
            # 写入状态文件
            with open(self.state_file, 'w', encoding='utf-8') as f:
                json.dump(state_data, f, ensure_ascii=False, indent=2)
            
            logger.debug(f"隧道状态已保存到: {self.state_file}")
            
        except Exception as e:
            logger.error(f"保存隧道状态失败: {e}")
    
    def restore_tunnel_states(self, is_process_running_func, create_process_wrapper_func):
        """从文件恢复隧道状态
        
        Args:
            is_process_running_func: 检查进程是否运行的函数
            create_process_wrapper_func: 创建进程包装器的函数
        """
        if not self.state_file.exists():
            logger.info("未找到隧道状态文件，跳过恢复")
            return
        
        try:
            with open(self.state_file, 'r', encoding='utf-8') as f:
                state_data = json.load(f)
            
            recovered_count = 0
            for tunnel_id, saved_info in state_data.get("tunnels", {}).items():
                try:
                    # 检查进程是否仍在运行
                    pid = saved_info.get("pid")
                    if pid and is_process_running_func(pid):
                        # 重新关联进程
                        try:
                            process = psutil.Process(pid)
                            # 创建subprocess.Popen兼容对象
                            mock_process = create_process_wrapper_func(process)
                            
                            self.running_processes[tunnel_id] = mock_process
                            self.tunnel_info[tunnel_id] = saved_info
                            recovered_count += 1
                            
                            logger.info(f"恢复隧道: {tunnel_id}, PID: {pid}")
                            
                        except (psutil.NoSuchProcess, psutil.AccessDenied):
                            logger.warning(f"隧道 {tunnel_id} 的进程 {pid} 已不存在")
                    else:
                        logger.warning(f"隧道 {tunnel_id} 的进程已停止，将清理相关文件")
                        # 清理已停止进程的实例目录
                        instance_dir = Path(saved_info.get("instance_dir", ""))
                        if instance_dir.exists():
                            shutil.rmtree(instance_dir, ignore_errors=True)
                            
                except Exception as e:
                    logger.error(f"恢复隧道 {tunnel_id} 失败: {e}")
            
            logger.info(f"隧道状态恢复完成，成功恢复 {recovered_count} 个隧道")
            
            # 更新状态文件（移除已失效的隧道）
            self.save_tunnel_state()
            
        except Exception as e:
            logger.error(f"恢复隧道状态失败: {e}")
