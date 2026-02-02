#!/usr/bin/env python3
"""
数据模型定义
包含所有的请求和响应模型
"""

from datetime import datetime
from typing import Dict, Any, Optional

from pydantic import BaseModel, Field


class TunnelCreateRequest(BaseModel):
    """隧道创建请求"""
    tunnel_id: str = Field(..., description="隧道码ID")
    number: str = Field(..., description="隧道码编号") 
    token: str = Field(..., description="隧道码")
    port_start: Optional[int] = Field(None, description="起始端口，为空则自动分配")
    port_end: Optional[int] = Field(None, description="结束端口，为空则自动分配")
    band: int = Field(..., description="带宽(Mbps)")


class TunnelStopRequest(BaseModel):
    """隧道停止请求"""
    tunnel_id: str = Field(..., description="隧道码ID")


class TunnelStatusRequest(BaseModel):
    """隧道状态查询请求"""
    tunnel_id: Optional[str] = Field(None, description="隧道码ID，不提供则查询所有")


class NodeStatusResponse(BaseModel):
    """节点状态响应模型"""
    usage: Optional[str] = Field(None, description="节点负载")
    upload_total: Optional[str] = Field(None, description="上传流量总量")
    download_total: Optional[str] = Field(None, description="下载流量总量")
    cpu_usage: Optional[str] = Field(None, description="CPU当前占用", alias="CPUUsage")
    cpu_avg_1min: Optional[str] = Field(None, description="CPU 1分钟平均占用")
    memory_used: Optional[str] = Field(None, description="内存占用", alias="memoryUsed")
    memory_total: Optional[str] = Field(None, description="内存总量", alias="memoryTotal")
    memory_usage: Optional[str] = Field(None, description="内存使用率")
    network_upload_speed: Optional[str] = Field(None, description="实时上传速度")
    network_download_speed: Optional[str] = Field(None, description="实时下载速度")
    uptime: Optional[str] = Field(None, description="运行时间")
    active_tunnels: Optional[int] = Field(None, description="活跃隧道数量")
    samples_count: Optional[int] = Field(None, description="性能采样数量")
    node_id: Optional[str] = Field(None, description="节点ID")
    timestamp: Optional[str] = Field(None, description="时间戳")


class TrafficQueryRequest(BaseModel):
    """流量查询请求"""
    tunnel_id: Optional[str] = Field(None, description="隧道ID，不提供则查询所有隧道的流量总和")
    start_time: Optional[str] = Field(None, description="开始时间，ISO格式字符串，如：2026-01-19T00:00:00")
    end_time: Optional[str] = Field(None, description="结束时间，ISO格式字符串，如：2026-01-19T23:59:59")


class ResponseModel(BaseModel):
    """标准响应模型"""
    code: int = Field(..., description="响应代码")
    message: str = Field(..., description="响应消息")
    data: Optional[Dict[str, Any]] = Field(None, description="响应数据") 