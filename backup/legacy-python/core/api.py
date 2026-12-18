#!/usr/bin/env python3
"""
API路由定义
包含所有的FastAPI端点和路由处理
"""

from contextlib import asynccontextmanager
from datetime import datetime
from typing import Optional

from fastapi import FastAPI, HTTPException, Depends, status
from fastapi.security import HTTPBearer, HTTPAuthorizationCredentials

from .agent import NodeAgent
from utils.config import config
from utils.logger import logger
from utils.schemas import (
    TunnelCreateRequest,
    TunnelStopRequest,
    TunnelStatusRequest,
    TrafficQueryRequest,
    ResponseModel
)

# 全局实例变量
node_agent = None

@asynccontextmanager
async def lifespan(app: FastAPI):
    """应用生命周期管理"""
    global node_agent
    # Startup
    node_agent = NodeAgent()
    yield
    # Shutdown
    if node_agent:
        node_agent.cleanup_on_shutdown()

# 创建FastAPI应用
app = FastAPI(
    title="FRP子节点代理",
    description="FRP子节点代理服务，用于管理FRP进程",
    version="1.0.0",
    lifespan=lifespan
)

# 身份验证
security = HTTPBearer()

async def verify_token(credentials: HTTPAuthorizationCredentials = Depends(security)):
    """验证身份令牌"""
    if credentials.credentials != config.AUTH_TOKEN:
        logger.warning(f"无效的认证令牌: {credentials.credentials} ，当前令牌: {config.AUTH_TOKEN}")
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED,
            detail="无效的认证令牌",
            headers={"WWW-Authenticate": "Bearer"},
        )
    return credentials.credentials


@app.get("/health")
async def health_check():
    """健康检查"""
    return {
        "status": "healthy", 
        "node_id": config.NODE_ID, 
        "timestamp": datetime.now().isoformat()
    }


@app.post("/tunnel/create", response_model=ResponseModel)
async def create_tunnel(
    request: TunnelCreateRequest,
    _token: str = Depends(verify_token)
):
    """创建隧道"""
    if not node_agent:
        raise HTTPException(status_code=503, detail="服务尚未就绪")
    try:
        result = await node_agent.create_tunnel(request)
        return ResponseModel(
            code=200,
            message="隧道创建成功",
            data=result
        )
    except HTTPException:
        raise
    except Exception as e:
        logger.error(f"创建隧道异常: {e}")
        return ResponseModel(
            code=500,
            message="创建隧道失败",
            data={"error": str(e)}
        )


@app.post("/tunnel/stop", response_model=ResponseModel)
async def stop_tunnel(
    request: TunnelStopRequest,
    _token: str = Depends(verify_token)
):
    """停止隧道"""
    if not node_agent:
        raise HTTPException(status_code=503, detail="服务尚未就绪")
    try:
        result = await node_agent.stop_tunnel(request)
        return ResponseModel(
            code=200,
            message="隧道停止成功",
            data=result
        )
    except HTTPException:
        raise
    except Exception as e:
        logger.error(f"停止隧道异常: {e}")
        return ResponseModel(
            code=500,
            message="停止隧道失败",
            data={"error": str(e)}
        )


@app.get("/tunnel/status", response_model=ResponseModel)
async def get_tunnel_status(
    tunnel_id: Optional[str] = None,
    _token: str = Depends(verify_token)
):
    """获取隧道状态"""
    if not node_agent:
        raise HTTPException(status_code=503, detail="服务尚未就绪")
    try:
        request = TunnelStatusRequest(tunnel_id=tunnel_id)
        result = await node_agent.get_tunnel_status(request)
        return ResponseModel(
            code=200,
            message="查询成功",
            data=result
        )
    except HTTPException:
        raise
    except Exception as e:
        logger.error(f"查询隧道状态异常: {e}")
        return ResponseModel(
            code=500,
            message="查询失败",
            data={"error": str(e)}
        )


@app.get("/tunnel/numbers", response_model=ResponseModel)
async def get_online_tunnel_numbers(_token: str = Depends(verify_token)):
    """获取在线隧道编号信息（用于主插件快速查询隧道数量）"""
    if not node_agent:
        raise HTTPException(status_code=503, detail="服务尚未就绪")
    try:
        result = await node_agent.get_online_tunnel_numbers()
        return ResponseModel(
            code=200,
            message="获取在线隧道编号成功",
            data=result
        )
    except Exception as e:
        logger.error(f"获取在线隧道编号异常: {e}")
        return ResponseModel(
            code=500,
            message="获取在线隧道编号失败",
            data={"error": str(e)}
        )


@app.get("/node/status", response_model=ResponseModel)
async def get_node_status(_token: str = Depends(verify_token)):
    """获取节点系统状态"""
    if not node_agent:
        raise HTTPException(status_code=503, detail="服务尚未就绪")
    try:
        result = await node_agent.get_node_status()
        return ResponseModel(
            code=200,
            message="获取节点状态成功",
            data=result
        )
    except Exception as e:
        logger.error(f"获取节点状态异常: {e}")
        return ResponseModel(
            code=500,
            message="获取节点状态失败",
            data={"error": str(e)}
        )


@app.post("/admin/cleanup-orphans", response_model=ResponseModel)
async def cleanup_orphan_processes(_token: str = Depends(verify_token)):
    """清理孤儿FRP进程"""
    if not node_agent:
        raise HTTPException(status_code=503, detail="服务尚未就绪")
    try:
        node_agent._cleanup_orphan_processes()
        return ResponseModel(
            code=200,
            message="孤儿进程清理完成",
            data={"status": "success"}
        )
    except Exception as e:
        logger.error(f"清理孤儿进程异常: {e}")
        return ResponseModel(
            code=500,
            message="清理孤儿进程失败",
            data={"error": str(e)}
        )


@app.post("/admin/restore-state", response_model=ResponseModel)
async def restore_tunnel_state(_token: str = Depends(verify_token)):
    """手动恢复隧道状态"""
    if not node_agent:
        raise HTTPException(status_code=503, detail="服务尚未就绪")
    try:
        node_agent._restore_tunnel_states()
        return ResponseModel(
            code=200,
            message="隧道状态恢复完成",
            data={
                "restored_tunnels": len(node_agent.running_processes),
                "tunnel_ids": list(node_agent.running_processes.keys())
            }
        )
    except Exception as e:
        logger.error(f"恢复隧道状态异常: {e}")
        return ResponseModel(
            code=500,
            message="恢复隧道状态失败",
            data={"error": str(e)}
        )


@app.post("/admin/force-cleanup", response_model=ResponseModel)
async def force_cleanup_all(_token: str = Depends(verify_token)):
    """强制清理所有隧道进程"""
    if not node_agent:
        raise HTTPException(status_code=503, detail="服务尚未就绪")
    try:
        node_agent.cleanup_on_shutdown(force_stop_tunnels=True)
        return ResponseModel(
            code=200,
            message="强制清理完成",
            data={"status": "all_tunnels_stopped"}
        )
    except Exception as e:
        logger.error(f"强制清理异常: {e}")
        return ResponseModel(
            code=500,
            message="强制清理失败",
            data={"error": str(e)}
        )


@app.post("/traffic/query", response_model=ResponseModel)
async def query_traffic(
    request: TrafficQueryRequest,
    _token: str = Depends(verify_token)
):
    """查询流量数据
    
    支持查询单个隧道的流量或所有隧道的流量总和
    支持按时间范围查询
    """
    if not node_agent:
        raise HTTPException(status_code=503, detail="服务尚未就绪")
    try:
        result = await node_agent.get_tunnel_traffic(request)
        return ResponseModel(
            code=200,
            message="查询成功",
            data=result
        )
    except HTTPException:
        raise
    except Exception as e:
        logger.error(f"查询流量异常: {e}")
        return ResponseModel(
            code=500,
            message="查询流量失败",
            data={"error": str(e)}
        ) 