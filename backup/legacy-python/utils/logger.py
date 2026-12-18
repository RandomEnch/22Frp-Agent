"""
子节点代理独立日志系统
"""

import sys

from loguru import logger as loguru_logger

from .config import config


def setup_logger():
    """设置日志配置"""
    # 移除默认处理器
    loguru_logger.remove()
    
    # 控制台输出
    loguru_logger.add(
        sys.stdout,
        level=config.LOG_LEVEL,
        format="<green>{time:YYYY-MM-DD HH:mm:ss}</green> | "
               "<level>{level: <8}</level> | "
               "<cyan>{name}</cyan>:<cyan>{function}</cyan>:<cyan>{line}</cyan> | "
               "<level>{message}</level>",
        colorize=True
    )
    
    # 文件输出
    loguru_logger.add(
        config.get_log_file_path(),
        level=config.LOG_LEVEL,
        format="{time:YYYY-MM-DD HH:mm:ss} | {level: <8} | {name}:{function}:{line} | {message}",
        rotation=config.LOG_ROTATION,
        retention=config.LOG_RETENTION,
        encoding="utf-8"
    )
    
    loguru_logger.info(f"子节点代理日志系统初始化完成 - 节点ID: {config.NODE_ID}")
    return loguru_logger


# 导出配置好的日志器
logger = setup_logger() 