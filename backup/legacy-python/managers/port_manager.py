#!/usr/bin/env python3
"""
端口管理模块
负责端口范围的查找和冲突检查
"""

from typing import Dict, Any, Tuple

from fastapi import HTTPException

from utils.config import config
from utils.logger import logger


class PortManager:
    """端口管理器"""
    
    def __init__(self, running_processes: Dict, tunnel_info: Dict):
        self.running_processes = running_processes
        self.tunnel_info = tunnel_info
    
    def find_available_port_range(self, port_count: int = 10) -> Tuple[int, int]:
        """自动查找可用的端口范围
        
        Args:
            port_count: 需要分配的端口数量，默认10个
        
        Returns:
            (port_start, port_end) 可用的端口范围
        
        Raises:
            HTTPException: 如果找不到足够的可用端口
        """
        # 获取所有已占用的端口范围
        occupied_ranges = []
        for tunnel_id, info in self.tunnel_info.items():
            # 跳过已停止的隧道
            if tunnel_id not in self.running_processes:
                continue
            
            # 检查进程是否还在运行
            process = self.running_processes[tunnel_id]
            if process.poll() is not None:
                continue
            
            existing_port_start = info.get('port_start')
            existing_port_end = info.get('port_end')
            
            if existing_port_start is not None and existing_port_end is not None:
                occupied_ranges.append((existing_port_start, existing_port_end))
        
        # 从允许的端口范围起始位置开始遍历
        start_port = config.PORT_RANGE_START
        end_port = config.PORT_RANGE_END
        
        # 遍历查找可用的端口段
        current_start = start_port
        
        while current_start + port_count - 1 <= end_port:
            current_end = current_start + port_count - 1
            
            # 检查这个端口段是否与任何已占用的范围冲突
            has_conflict = False
            for occupied_start, occupied_end in occupied_ranges:
                # 检查是否有重叠：current_start <= occupied_end 且 current_end >= occupied_start
                if current_start <= occupied_end and current_end >= occupied_start:
                    has_conflict = True
                    # 如果冲突，跳过整个被占用的范围，从被占用范围之后继续查找
                    current_start = occupied_end + 1
                    break
            
            # 如果没有冲突，找到可用端口段
            if not has_conflict:
                logger.info(f"找到可用端口段: {current_start}-{current_end}")
                return current_start, current_end
        
        # 如果找不到可用端口段，抛出异常
        raise HTTPException(
            status_code=400,
            detail=f"无法找到 {port_count} 个连续的可用端口（端口范围: {start_port}-{end_port}）"
        )
    
    def check_port_conflict(self, new_port_start: int, new_port_end: int, exclude_tunnel_id: str = None) -> Tuple[bool, str]:
        """检查端口范围是否与其他已存在的隧道冲突
        
        Args:
            new_port_start: 新隧道的起始端口
            new_port_end: 新隧道的结束端口
            exclude_tunnel_id: 排除的隧道ID（用于更新场景）
        
        Returns:
            (是否有冲突, 冲突信息)
        """
        # 新隧道的主端口（bind_port）
        new_base_port = new_port_start - 1
        
        # 检查所有已存在的隧道
        for tunnel_id, info in self.tunnel_info.items():
            # 跳过排除的隧道
            if exclude_tunnel_id and tunnel_id == exclude_tunnel_id:
                continue
            
            # 跳过已停止的隧道（不在运行中的进程）
            if tunnel_id not in self.running_processes:
                continue
            
            # 检查进程是否还在运行
            process = self.running_processes[tunnel_id]
            if process.poll() is not None:
                continue
            
            existing_port_start = info.get('port_start')
            existing_port_end = info.get('port_end')
            
            if existing_port_start is None or existing_port_end is None:
                continue
            
            existing_base_port = existing_port_start - 1
            
            # 检查主端口（bind_port）是否冲突
            if new_base_port == existing_base_port:
                return True, f"主端口 {new_base_port} 已被隧道 {tunnel_id} 占用（端口范围: {existing_port_start}-{existing_port_end}）"
            
            # 检查端口范围是否重叠
            # 两个范围重叠的条件：new_start <= existing_end 且 new_end >= existing_start
            if new_port_start <= existing_port_end and new_port_end >= existing_port_start:
                return True, f"端口范围 {new_port_start}-{new_port_end} 与隧道 {tunnel_id} 的端口范围 {existing_port_start}-{existing_port_end} 重叠"
        
        return False, ""
