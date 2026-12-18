#!/usr/bin/env python3
"""
FRP管理模块
负责FRP配置文件的生成、文件复制和进程启动/停止
"""

import os
import signal
import shutil
import subprocess
import sys
import time
from pathlib import Path
from typing import Dict, Any

from utils.config import config
from utils.logger import logger


class FRPManager:
    """FRP管理器"""
    
    def __init__(self, running_processes: Dict, tunnel_info: Dict):
        self.running_processes = running_processes
        self.tunnel_info = tunnel_info
    
    def check_frp_source(self):
        """检查FRP源文件是否存在"""
        if not config.FRP_SOURCE_DIR.exists():
            raise Exception(f"FRP源目录不存在: {config.FRP_SOURCE_DIR}")
        
        frps_files = list(config.FRP_SOURCE_DIR.glob("frps*"))
        if not frps_files:
            raise Exception(f"FRP源目录中未找到frps文件: {config.FRP_SOURCE_DIR}")
        
        logger.info(f"FRP源文件检查完成，找到文件: {[f.name for f in frps_files]}")
    
    def generate_frp_config(self, port_start: int, port_end: int, token: str, band: int, tunnel_id: str) -> str:
        """生成FRP配置文件内容
        
        根据端口范围生成合适的FRP服务器配置
        - 当port_end > port_start时，使用范围端口穿透模式
        - 当port_end == port_start时，使用单端口穿透模式
        
        Args:
            port_start: 起始端口
            port_end: 结束端口
            token: 认证令牌
            band: 带宽限制(MB)
            tunnel_id: 隧道ID
        """
        # 动态计算端口(参考Java逻辑，但这里使用传入的端口范围)
        base_port = port_start - 1  # 主端口比允许端口范围小1
        
        # 基础配置
        config_content = f"""[common]
bind_port = {base_port}
kcp_bind_port = {base_port}
token = {token}
"""
        
        # 判断是否为范围端口穿透
        is_port_range = port_end > port_start
        
        if is_port_range:
            # 范围端口穿透：使用allow_ports配置
            config_content += f"allow_ports = {port_start}-{port_end}\n"
        else:
            # 单端口穿透：直接使用指定端口
            config_content += f"allow_ports = {port_start}\n"
        
        # 添加公共配置
        
        config_content += f"""
# 性能和安全配置
max_pool_count = 5
max_ports_per_client = 0
authentication_timeout = 900
tcp_mux = true
bandwidth_limit = {band}MB
"""
        
        return config_content
    
    def copy_frp_files(self, tunnel_id: str):
        """复制FRP文件到实例目录"""
        instance_dir = config.FRP_WORK_DIR / f"frps_{tunnel_id}"
        
        # 如果目录已存在，先删除
        if instance_dir.exists():
            shutil.rmtree(instance_dir)
        
        # 创建实例目录
        instance_dir.mkdir()
        
        # 复制所有文件
        for file_path in config.FRP_SOURCE_DIR.iterdir():
            if file_path.is_file():
                dest_path = instance_dir / file_path.name
                shutil.copy2(file_path, dest_path)
                
                # 如果是可执行文件，设置执行权限
                if file_path.name.startswith('frps'):
                    dest_path.chmod(0o755)
        
        logger.info(f"FRP文件复制完成: {instance_dir}")
        return instance_dir
    
    def start_frp_process(self, tunnel_id: str, instance_dir: Path) -> subprocess.Popen:
        """启动FRP进程（分离模式，确保进程独立运行）"""
        # 确定使用的可执行文件
        if sys.platform.startswith('win'):
            frps_exe = instance_dir / "frps.exe"
        else:
            frps_exe = instance_dir / "frps"
        
        if not frps_exe.exists():
            raise Exception(f"FRP可执行文件不存在: {frps_exe}")
        
        # 配置文件路径
        config_file = instance_dir / "frps.ini"
        
        # 启动命令
        cmd = [str(frps_exe), "-c", str(config_file)]
        
        try:
            # 设置进程启动参数，确保进程独立运行
            if sys.platform.startswith('win'):
                # Windows: 创建新的进程组，分离进程
                creation_flags = (
                    subprocess.CREATE_NEW_PROCESS_GROUP | 
                    subprocess.DETACHED_PROCESS |
                    subprocess.CREATE_NO_WINDOW
                )
                process = subprocess.Popen(
                    cmd,
                    cwd=str(instance_dir),
                    stdout=subprocess.DEVNULL,
                    stderr=subprocess.DEVNULL,
                    stdin=subprocess.DEVNULL,
                    creationflags=creation_flags
                )
            else:
                # Linux/Unix: 优先尝试使用setsid创建新会话，如果失败则使用基本模式
                process = None
                try:
                    # 尝试使用setsid创建新会话，分离进程
                    process = subprocess.Popen(
                        cmd,
                        cwd=str(instance_dir),
                        stdout=subprocess.DEVNULL,
                        stderr=subprocess.DEVNULL,
                        stdin=subprocess.DEVNULL,
                        preexec_fn=os.setsid,  # 创建新会话，分离进程
                        # start_new_session=True
                    )
                    logger.debug(f"FRP进程使用setsid模式启动 - 隧道ID: {tunnel_id}")
                except (OSError, PermissionError) as setsid_error:
                    # setsid失败时的fallback方案
                    logger.warning(f"setsid启动失败 ({setsid_error}), 使用基本模式启动FRP进程")
                    process = subprocess.Popen(
                        cmd,
                        cwd=str(instance_dir),
                        stdout=subprocess.DEVNULL,
                        stderr=subprocess.DEVNULL,
                        stdin=subprocess.DEVNULL,
                        start_new_session=True  # 仅使用start_new_session
                    )
                    logger.debug(f"FRP进程使用基本模式启动 - 隧道ID: {tunnel_id}")
            
            # 等待一下确保进程启动
            time.sleep(2)
            
            # 检查进程是否正常运行
            if process.poll() is not None:
                error_msg = f"FRP进程启动失败，进程立即退出，请检查配置文件: {config_file}"
                logger.error(error_msg)
                raise Exception(error_msg)
            
            logger.info(f"FRP进程启动成功 - PID: {process.pid}, 隧道ID: {tunnel_id}")
            # logger.info(f"进程已分离，不会随Agent服务重启而终止")
            return process
            
        except Exception as e:
            logger.error(f"启动FRP进程失败: {e}")
            raise
    
    def stop_frp_process(self, tunnel_id: str):
        """停止FRP进程"""
        if tunnel_id not in self.running_processes:
            return False
        
        process = self.running_processes[tunnel_id]
        
        try:
            # 这里采用更稳妥的 terminate -> kill，并在必要时尝试杀进程树。
            if sys.platform.startswith('win'):
                try:
                    # terminate() 在 Windows 上等价于 TerminateProcess
                    process.terminate()
                except Exception as te:
                    logger.warning(f"Windows terminate 失败({te}), 将尝试 kill/进程树终止")
            else:
                # Unix/Linux/Mac
                process.terminate()

            # 缩短等待时间，增加重试机制
            timeout = 5
            for _ in range(3):  # 最多重试3次
                try:
                    process.wait(timeout=timeout)
                    break
                except subprocess.TimeoutExpired:
                    if sys.platform.startswith('win'):
                        # 先尝试直接kill
                        try:
                            process.kill()
                        except Exception:
                            pass
                        # 再尝试杀进程树（防止子进程遗留）。
                        try:
                            subprocess.run(
                                ["taskkill", "/PID", str(process.pid), "/T", "/F"],
                                stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL,
                                check=False
                            )
                        except Exception:
                            pass
                    else:
                        # Unix系统发送SIGKILL
                        os.killpg(os.getpgid(process.pid), signal.SIGKILL) if hasattr(os, 'getpgid') else process.kill()

            # 确认进程已结束
            if process.poll() is None:
                # 最后的尝试
                try:
                    process.kill()
                    process.wait(timeout=2)
                except:
                    pass
            
            # 清理资源
            del self.running_processes[tunnel_id]
            if tunnel_id in self.tunnel_info:
                del self.tunnel_info[tunnel_id]
            
            # 删除实例目录
            instance_dir = config.FRP_WORK_DIR / f"frps_{tunnel_id}"
            if instance_dir.exists():
                shutil.rmtree(instance_dir)
            
            logger.info(f"FRP进程停止成功 - 隧道ID: {tunnel_id}")
            return True
            
        except Exception as e:
            logger.error(f"停止FRP进程失败: {e}")
            return False
