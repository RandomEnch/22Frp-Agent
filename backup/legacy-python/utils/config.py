"""
子节点代理配置
完全独立的配置系统，不依赖主API服务
支持自动读取 .env 文件
"""

import os
from pathlib import Path
from typing import Optional
from pydantic import Field
from pydantic_settings import SettingsConfigDict, BaseSettings


class NodeConfig(BaseSettings):
    """子节点配置类 - 支持自动读取 .env 文件"""
    
    model_config = SettingsConfigDict(
        env_file=".env",
        env_file_encoding="utf-8",
        case_sensitive=False,
        extra="ignore"
    )
    
        # 服务配置
    HOST: str = Field(default="0.0.0.0", description="节点服务监听地址")
    PORT: int = Field(default=8080, description="节点服务监听端口")
        
        # 认证配置
    AUTH_TOKEN: str = Field(default="default_node_token_change_me", description="节点认证令牌")
        
        # 节点信息
    NODE_ID: str = Field(default="node001", description="节点唯一标识")
    NODE_NAME: str = Field(default="默认节点", description="节点显示名称")
        
        # 端口范围配置
    PORT_RANGE_START: int = Field(default=10000, description="端口范围起始端口")
    PORT_RANGE_END: int = Field(default=60000, description="端口范围结束端口")
    
    # 日志配置
    LOG_LEVEL: str = Field(default="INFO", description="日志级别")
    LOG_ROTATION: str = Field(default="1 day", description="日志轮转周期")
    LOG_RETENTION: str = Field(default="7 days", description="日志保留时间")
    
    # FRP配置
    FRP_SOURCE_DIR: Optional[Path] = Field(default=None, description="FRP源码目录")
    FRP_WORK_DIR: Optional[Path] = Field(default=None, description="FRP工作目录")
    LOG_DIR: Optional[Path] = Field(default=None, description="日志目录")
    
    def __init__(self, **kwargs):
        super().__init__(**kwargs)
        
        # 获取项目根目录（config.py 所在目录的父目录）
        project_root = Path(__file__).parent.parent.absolute()
        
        # 设置默认路径（相对于项目根目录）
        if self.FRP_SOURCE_DIR is None:
            self.FRP_SOURCE_DIR = project_root / "frp"
        elif isinstance(self.FRP_SOURCE_DIR, str):
            self.FRP_SOURCE_DIR = Path(self.FRP_SOURCE_DIR)
            
        if self.FRP_WORK_DIR is None:
            self.FRP_WORK_DIR = project_root / "frps_instances"
        elif isinstance(self.FRP_WORK_DIR, str):
            self.FRP_WORK_DIR = Path(self.FRP_WORK_DIR)
            
        if self.LOG_DIR is None:
            self.LOG_DIR = project_root / "logs"
        elif isinstance(self.LOG_DIR, str):
            self.LOG_DIR = Path(self.LOG_DIR)
        
        # 确保必要目录存在
        self.FRP_WORK_DIR.mkdir(exist_ok=True)
        self.LOG_DIR.mkdir(exist_ok=True)
    
    def validate(self) -> bool:
        """验证配置是否有效"""
        if not self.NODE_ID:
            raise ValueError("NODE_ID 不能为空")
        
        if not self.AUTH_TOKEN or self.AUTH_TOKEN == "default_node_token_change_me":
            raise ValueError("必须设置有效的 NODE_AUTH_TOKEN")
        
        if not self.FRP_SOURCE_DIR.exists():
            raise ValueError(
                "FRP源目录不存在: {path}\n"
                "请确保以下任一方式配置正确：\n"
                "1) 在项目根目录放置 frp/ 目录，并包含 frps 或 frps.exe\n"
                "2) 在 .env 中设置 FRP_SOURCE_DIR 为实际FRP目录（绝对路径或相对路径）\n"
                "当前路径: {path}".format(path=self.FRP_SOURCE_DIR)
            )
        
        # 验证端口范围配置
        if self.PORT_RANGE_START >= self.PORT_RANGE_END:
            raise ValueError(f"端口范围配置无效: 起始端口({self.PORT_RANGE_START})必须小于结束端口({self.PORT_RANGE_END})")
        
        if self.PORT_RANGE_START < 1 or self.PORT_RANGE_END > 65535:
            raise ValueError(f"端口范围必须在1-65535之间: {self.PORT_RANGE_START}-{self.PORT_RANGE_END}")
        
        return True
    
    def get_log_file_path(self) -> str:
        """获取日志文件路径"""
        return str(self.LOG_DIR / f"node_agent_{self.NODE_ID}_{{time}}.log")
    
    def to_dict(self) -> dict:
        """将配置转换为字典格式"""
        return {
            "HOST": self.HOST,
            "PORT": self.PORT,
            "AUTH_TOKEN": self.AUTH_TOKEN,
            "NODE_ID": self.NODE_ID,
            "NODE_NAME": self.NODE_NAME,
            "PORT_RANGE_START": self.PORT_RANGE_START,
            "PORT_RANGE_END": self.PORT_RANGE_END,
            "LOG_LEVEL": self.LOG_LEVEL,
            "LOG_ROTATION": self.LOG_ROTATION,
            "LOG_RETENTION": self.LOG_RETENTION,
            "FRP_SOURCE_DIR": str(self.FRP_SOURCE_DIR),
            "FRP_WORK_DIR": str(self.FRP_WORK_DIR),
            "LOG_DIR": str(self.LOG_DIR),
        }


# 全局配置实例
config = NodeConfig() 