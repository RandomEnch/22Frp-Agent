#!/usr/bin/env python3
"""
应用主程序入口
负责启动服务和处理系统信号
"""

import signal
import sys

import uvicorn

from .api import app
from utils.config import config
from utils.logger import logger


def signal_handler(signum, frame):
    """信号处理器 - 正常关闭时保持隧道运行"""
    from .api import node_agent
    logger.info(f"收到信号 {signum}，开始关闭服务...")
    logger.info("正常关闭模式：保持FRP隧道进程运行")
    if node_agent:
        # 正常关闭：不停止隧道进程，只保存状态
        node_agent.cleanup_on_shutdown(force_stop_tunnels=False)
    sys.exit(0)


def main():
    """主程序入口"""
    # 注册信号处理
    signal.signal(signal.SIGINT, signal_handler)
    signal.signal(signal.SIGTERM, signal_handler)
    
    # 启动服务
    logger.info(f"启动FRP子节点代理服务 - 地址: {config.HOST}:{config.PORT}")
    uvicorn.run(
        app,
        host=config.HOST,
        port=config.PORT,
        reload=False
    )


if __name__ == "__main__":
    main() 