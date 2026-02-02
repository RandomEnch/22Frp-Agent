#!/usr/bin/env python3
"""
进程管理模块
负责FRP进程的扫描、管理和清理
"""

import os
import signal
import subprocess
from pathlib import Path
from typing import Dict, Any, Optional

import psutil

from utils.config import config
from utils.logger import logger


class ProcessWrapper:
    """兼容subprocess.Popen的进程包装器"""
    
    def __init__(self, process):
        self.process = process
        self.pid = process.pid
    
    def poll(self):
        """检查进程是否还在运行"""
        try:
            if self.process.is_running():
                return None  # 进程仍在运行
            else:
                return 0  # 进程已结束
        except psutil.NoSuchProcess:
            return 0
    
    def terminate(self):
        """终止进程"""
        try:
            self.process.terminate()
        except psutil.NoSuchProcess:
            pass
    
    def kill(self):
        """强制杀死进程"""
        try:
            self.process.kill()
        except psutil.NoSuchProcess:
            pass
    
    def wait(self, timeout=None):
        """等待进程结束"""
        try:
            return self.process.wait(timeout=timeout)
        except psutil.NoSuchProcess:
            return 0
    
    def send_signal(self, sig):
        """发送信号给进程"""
        try:
            self.process.send_signal(sig)
        except psutil.NoSuchProcess:
            pass


class ProcessManager:
    """进程管理器"""
    
    def __init__(self, running_processes: Dict, tunnel_info: Dict):
        self.running_processes = running_processes
        self.tunnel_info = tunnel_info
    
    def is_process_running(self, pid: int) -> bool:
        """检查进程是否正在运行"""
        try:
            process = psutil.Process(pid)
            return process.is_running() and process.name().startswith("frps")
        except (psutil.NoSuchProcess, psutil.AccessDenied):
            return False
    
    def create_process_wrapper(self, psutil_process):
        """创建兼容subprocess.Popen的进程包装器"""
        return ProcessWrapper(psutil_process)
    
    def is_managed_frps_process(self, proc, cmdline, cwd):
        """判断frps进程是否属于当前程序管理"""
        try:
            # 方法1: 检查工作目录是否在我们的工作目录下
            if cwd and str(config.FRP_WORK_DIR) in cwd and 'frps_' in cwd:
                return True
            
            # 方法2: 检查命令行参数中的配置文件路径
            if cmdline and len(cmdline) >= 3:
                for i, arg in enumerate(cmdline):
                    if arg == '-c' and i + 1 < len(cmdline):
                        config_path = cmdline[i + 1]
                        if str(config.FRP_WORK_DIR) in config_path and 'frps_' in config_path:
                            return True
            
            # 方法3: 检查进程是否在我们的实例目录中运行
            if cwd:
                cwd_path = Path(cwd)
                work_dir_path = Path(config.FRP_WORK_DIR)
                try:
                    cwd_path.relative_to(work_dir_path)
                    # 如果没有抛出异常，说明是子目录
                    return cwd_path.name.startswith('frps_')
                except ValueError:
                    # 不是子目录
                    pass
            
            return False
            
        except Exception as e:
            logger.debug(f"判断进程归属时出错: {e}")
            return False
    
    def extract_tunnel_id_from_process(self, proc, cmdline, cwd):
        """从进程信息中提取隧道ID"""
        try:
            # 方法1: 从工作目录提取
            if cwd:
                cwd_path = Path(cwd)
                if cwd_path.name.startswith('frps_'):
                    return cwd_path.name[5:]  # 去掉 'frps_' 前缀
            
            # 方法2: 从配置文件路径提取
            if cmdline and len(cmdline) >= 3:
                for i, arg in enumerate(cmdline):
                    if arg == '-c' and i + 1 < len(cmdline):
                        config_path = Path(cmdline[i + 1])
                        if config_path.parent.name.startswith('frps_'):
                            return config_path.parent.name[5:]
            
            return None
            
        except Exception as e:
            logger.debug(f"提取隧道ID时出错: {e}")
            return None
    
    def recover_tunnel_info_from_instance(self, tunnel_id, pid):
        """从实例目录恢复隧道信息"""
        try:
            instance_dir = config.FRP_WORK_DIR / f"frps_{tunnel_id}"
            config_file = instance_dir / "frps.ini"
            
            if not config_file.exists():
                logger.warning(f"隧道 {tunnel_id} 的配置文件不存在: {config_file}")
                return
            
            # 解析配置文件获取隧道信息
            config_content = config_file.read_text(encoding='utf-8')
            
            # 提取基本信息
            bind_port = None
            token = None
            allow_ports = None
            
            for line in config_content.split('\n'):
                line = line.strip()
                if line.startswith('bind_port'):
                    bind_port = int(line.split('=')[1].strip())
                elif line.startswith('token'):
                    token = line.split('=')[1].strip()
                elif line.startswith('allow_ports'):
                    allow_ports = line.split('=')[1].strip()
            
            # 解析端口范围
            port_start = bind_port + 1 if bind_port else None
            port_end = port_start
            
            if allow_ports and '-' in allow_ports:
                port_range = allow_ports.split('-')
                port_start = int(port_range[0])
                port_end = int(port_range[1])
            elif allow_ports:
                port_start = port_end = int(allow_ports)
            
            # 创建隧道信息
            self.tunnel_info[tunnel_id] = {
                "tunnel_id": tunnel_id,
                "number": f"recovered_{tunnel_id}",
                "token": token or "unknown",
                "port_start": port_start,
                "port_end": port_end,
                "band": "unknown",
                "is_port_range": port_end > port_start if port_start and port_end else False,
                "created_at": "recovered",
                "instance_dir": str(instance_dir),
                "pid": pid
            }
            
            logger.info(f"已从实例目录恢复隧道信息: {tunnel_id}")
            
        except Exception as e:
            logger.error(f"从实例目录恢复隧道信息失败: {e}")
            # 创建最小信息
            self.tunnel_info[tunnel_id] = {
                "tunnel_id": tunnel_id,
                "number": f"recovered_{tunnel_id}",
                "token": "unknown",
                "port_start": None,
                "port_end": None,
                "band": "unknown",
                "is_port_range": False,
                "created_at": "recovered",
                "instance_dir": str(config.FRP_WORK_DIR / f"frps_{tunnel_id}"),
                "pid": pid,
                "recovery_error": str(e)
            }
    
    def scan_and_manage_frps_processes(self):
        """扫描系统中的frps进程，将属于当前程序的进程加入管理"""
        try:
            logger.info("扫描系统中的frps进程...")
            
            # 查找所有FRP相关进程
            frp_processes = []
            for proc in psutil.process_iter(['pid', 'name', 'cmdline', 'cwd']):
                try:
                    if proc.info['name'] and proc.info['name'].startswith('frps'):
                        frp_processes.append(proc)
                except (psutil.NoSuchProcess, psutil.AccessDenied):
                    continue
            
            if not frp_processes:
                logger.debug("未发现运行中的frps进程")
                return
            
            managed_count = 0
            for proc in frp_processes:
                try:
                    # 检查进程的工作目录和命令行参数
                    cmdline = proc.cmdline()
                    cwd = proc.cwd() if hasattr(proc, 'cwd') else None
                    
                    # 判断是否属于当前程序管理的实例
                    if self.is_managed_frps_process(proc, cmdline, cwd):
                        tunnel_id = self.extract_tunnel_id_from_process(proc, cmdline, cwd)
                        if tunnel_id and tunnel_id not in self.running_processes:
                            # 将进程加入管理
                            process_wrapper = self.create_process_wrapper(proc)
                            self.running_processes[tunnel_id] = process_wrapper
                            
                            # 如果隧道信息不存在，尝试从实例目录恢复
                            if tunnel_id not in self.tunnel_info:
                                self.recover_tunnel_info_from_instance(tunnel_id, proc.pid)
                            
                            managed_count += 1
                            logger.info(f"已将现有frps进程加入管理: 隧道ID={tunnel_id}, PID={proc.pid}")
                    
                except (psutil.NoSuchProcess, psutil.AccessDenied) as e:
                    logger.debug(f"无法访问进程信息: {e}")
                except Exception as e:
                    logger.warning(f"处理frps进程时出错: {e}")
            
            logger.info(f"进程扫描完成，已管理 {managed_count} 个现有frps进程")
            
        except Exception as e:
            logger.error(f"扫描frps进程失败: {e}")
    
    def cleanup_orphan_processes(self):
        """清理真正的孤儿进程（只清理不属于当前程序管理的FRP进程）"""
        try:
            # 查找所有FRP相关进程
            frp_processes = []
            for proc in psutil.process_iter(['pid', 'name', 'cmdline', 'cwd']):
                try:
                    if proc.info['name'] and proc.info['name'].startswith('frps'):
                        frp_processes.append(proc)
                except (psutil.NoSuchProcess, psutil.AccessDenied):
                    continue
            
            if not frp_processes:
                logger.debug("未发现FRP进程")
                return
            
            orphan_processes = []
            managed_pids = {proc.pid for proc in self.running_processes.values() if hasattr(proc, 'pid')}
            
            for proc in frp_processes:
                try:
                    # 跳过已经在管理中的进程
                    if proc.pid in managed_pids:
                        logger.debug(f"跳过已管理的frps进程: PID {proc.pid}")
                        continue
                    
                    # 检查是否属于当前程序管理的实例
                    cmdline = proc.cmdline()
                    cwd = proc.cwd() if hasattr(proc, 'cwd') else None
                    
                    if self.is_managed_frps_process(proc, cmdline, cwd):
                        # 这个进程应该属于我们管理，但没有在运行列表中
                        # 可能是扫描阶段遗漏的，尝试再次加入管理
                        tunnel_id = self.extract_tunnel_id_from_process(proc, cmdline, cwd)
                        if tunnel_id and tunnel_id not in self.running_processes:
                            logger.info(f"发现遗漏的管理进程，加入管理: 隧道ID={tunnel_id}, PID={proc.pid}")
                            process_wrapper = self.create_process_wrapper(proc)
                            self.running_processes[tunnel_id] = process_wrapper
                            if tunnel_id not in self.tunnel_info:
                                self.recover_tunnel_info_from_instance(tunnel_id, proc.pid)
                        continue
                    
                    # 这是真正的孤儿进程（不属于当前程序管理）
                    orphan_processes.append(proc)
                    
                except (psutil.NoSuchProcess, psutil.AccessDenied) as e:
                    logger.debug(f"检查进程时出错: {e}")
            
            if not orphan_processes:
                logger.debug("未发现需要清理的孤儿FRP进程")
                return
            
            logger.info(f"发现 {len(orphan_processes)} 个孤儿FRP进程，开始清理...")
            
            for proc in orphan_processes:
                try:
                    logger.info(f"终止孤儿FRP进程: PID {proc.pid}")
                    proc.terminate()
                    
                    # 等待进程结束
                    try:
                        proc.wait(timeout=5)
                        logger.debug(f"孤儿进程已正常结束: PID {proc.pid}")
                    except psutil.TimeoutExpired:
                        # 强制杀死进程
                        proc.kill()
                        logger.warning(f"强制杀死孤儿FRP进程: PID {proc.pid}")
                            
                except (psutil.NoSuchProcess, psutil.AccessDenied) as e:
                    logger.debug(f"清理孤儿进程时出错: {e}")
            
            logger.info(f"孤儿进程清理完成，清理了 {len(orphan_processes)} 个进程")
            
        except Exception as e:
            logger.error(f"清理孤儿进程失败: {e}")
