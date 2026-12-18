#!/bin/bash

echo '创建并部署服务...'

# 目标端口
TARGET_PORT=2149

# 获取当前用户名
CURRENT_USER=$(whoami)

# 获取当前脚本所在目录
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# 虚拟环境目录
VENV_DIR="$SCRIPT_DIR/venv"

# 检查端口占用情况
echo "检查端口 $TARGET_PORT 占用情况..."

# 检查是否有进程监听指定端口
PORT_PID=$(lsof -ti :$TARGET_PORT 2>/dev/null | head -n1)

if [ ! -z "$PORT_PID" ]; then
    echo "端口 $TARGET_PORT 被进程 PID: $PORT_PID 占用"
    
    # 获取进程详细信息
    PROCESS_INFO=$(ps -p $PORT_PID -o pid,ppid,cmd 2>/dev/null)
    echo "进程信息:"
    echo "$PROCESS_INFO"
    
    # 尝试查找相关系统服务
    SERVICE_NAME=""
    
    # 方法1: 通过systemctl查找相关服务
    echo "查找关联的系统服务..."
    SERVICE_NAME=$(sudo systemctl --no-pager --no-legend list-units --all --type=service | \
        grep -E "running|active" | \
        awk '{print $1}' | \
        while read service; do
            # 获取服务的主进程PID
            MAIN_PID=$(sudo systemctl show "$service" --property=MainPID --value 2>/dev/null)
            if [ "$MAIN_PID" = "$PORT_PID" ]; then
                echo "$service"
                break
            fi
        done)
    
    # 方法2: 通过进程名查找可能的服务
    if [ -z "$SERVICE_NAME" ]; then
        PROCESS_NAME=$(ps -p $PORT_PID -o comm= 2>/dev/null)
        echo "进程名: $PROCESS_NAME"
        
        # 根据进程名查找可能的服务
        SERVICE_NAME=$(sudo systemctl --no-pager --no-legend list-units --all --type=service | \
            grep -i "$PROCESS_NAME" | \
            grep -E "\.service" | \
            head -n1 | \
            awk '{print $1}')
    fi
    
    if [ ! -z "$SERVICE_NAME" ]; then
        echo "找到相关服务: $SERVICE_NAME"
        
        # 停止服务
        echo "停止服务: $SERVICE_NAME"
        sudo systemctl stop "$SERVICE_NAME" 2>/dev/null
        
        # 禁用服务（如果是我们自己的服务，后续会重新启用）
        if [[ "$SERVICE_NAME" == *"22frp"* ]] || [[ "$SERVICE_NAME" == *"frp"* ]]; then
            echo "禁用服务: $SERVICE_NAME"
            sudo systemctl disable "$SERVICE_NAME" 2>/dev/null
            echo "服务 $SERVICE_NAME 已停止并禁用"
        else
            echo "停止其他服务: $SERVICE_NAME (未禁用，可能为系统服务)"
        fi
        
        # 等待服务停止
        sleep 2
    else
        echo "未找到关联的系统服务"
    fi
    
    # 再次检查端口是否还被占用
    PORT_PID=$(lsof -ti :$TARGET_PORT 2>/dev/null | head -n1)
    if [ ! -z "$PORT_PID" ]; then
        echo "端口仍然被占用，尝试终止进程 PID: $PORT_PID"
        
        # 尝试优雅终止
        kill $PORT_PID 2>/dev/null
        sleep 1
        
        # 检查是否已终止
        if ps -p $PORT_PID > /dev/null 2>&1; then
            echo "进程仍在运行，强制终止..."
            kill -9 $PORT_PID 2>/dev/null
            sleep 1
        fi
        
        echo "进程已终止"
    fi
    
    # 最终确认端口是否已释放
    if lsof -ti :$TARGET_PORT >/dev/null 2>&1; then
        echo "警告：端口 $TARGET_PORT 仍然被占用，部署可能会失败"
    else
        echo "端口 $TARGET_PORT 已释放"
    fi
else
    echo "端口 $TARGET_PORT 未被占用"
fi

echo -e "\n继续部署流程...\n"

# 创建和配置虚拟环境
echo '配置Python虚拟环境...'

# 检查是否已安装Python3
if ! command -v python3 &> /dev/null; then
    echo "错误：未安装Python3，请先安装Python3"
    exit 1
fi

# 如果虚拟环境已存在，先删除
if [ -d "$VENV_DIR" ]; then
    echo "发现已存在的虚拟环境，删除后重新创建..."
    rm -rf "$VENV_DIR"
fi

# 创建虚拟环境
echo "创建虚拟环境到: $VENV_DIR"
python3 -m venv "$VENV_DIR"

if [ $? -ne 0 ]; then
    echo "错误：创建虚拟环境失败"
    echo "可能需要安装 python3-venv 包:"
    echo "Ubuntu/Debian: sudo apt-get install python3-venv"
    echo "CentOS/RHEL: sudo yum install python3-virtualenv 或 python3-venv"
    exit 1
fi

# 激活虚拟环境
echo "激活虚拟环境..."
source "$VENV_DIR/bin/activate"

# 升级pip
echo "升级pip..."
"$VENV_DIR/bin/pip" install --upgrade pip -i https://pypi.mirrors.ustc.edu.cn/simple/

# 安装依赖
if [ -f "$SCRIPT_DIR/requirements.txt" ]; then
    echo "安装依赖包..."
    "$VENV_DIR/bin/pip" install -i https://pypi.mirrors.ustc.edu.cn/simple/ -r "$SCRIPT_DIR/requirements.txt"
    
    if [ $? -eq 0 ]; then
        echo "依赖安装成功！"
    else
        echo "警告：依赖安装可能失败，请检查 requirements.txt 文件"
    fi
else
    echo "未找到 requirements.txt 文件，跳过依赖安装"
fi

# 退出虚拟环境（脚本会继续执行）
deactivate

echo "虚拟环境配置完成！"
echo "Python解释器路径: $VENV_DIR/bin/python"

# 检查并删除可能存在的旧服务文件
if [ -f "/etc/systemd/system/22frp.service" ]; then
    echo "发现已存在的服务文件，停止并禁用旧服务..."
    sudo systemctl stop 22frp.service 2>/dev/null
    sudo systemctl disable 22frp.service 2>/dev/null
    echo "旧服务已停止并禁用"
fi

# 创建 systemd 服务文件
sudo tee /etc/systemd/system/22frp.service > /dev/null << EOF
[Unit]
Description=22Frp Service
After=network.target

[Service]
Type=simple
Restart=always
User=$CURRENT_USER
WorkingDirectory=$SCRIPT_DIR
ExecStart=$VENV_DIR/bin/python $SCRIPT_DIR/app.py
Environment="PATH=$VENV_DIR/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
StandardOutput=journal
StandardError=journal

[Install]
WantedBy=multi-user.target
EOF

echo "服务文件已创建，使用虚拟环境中的Python解释器"

# 重新加载 systemd 配置
sudo systemctl daemon-reload

# 启用服务
sudo systemctl enable 22frp.service

# 启动服务
sudo systemctl start 22frp.service

echo "服务部署完成！"

# 等待服务启动
sleep 2

# 查看服务状态
echo -e "\n服务状态:"
systemctl status 22frp.service --no-pager

# 检查端口是否已成功监听
echo -e "\n检查端口监听情况:"
if lsof -ti :$TARGET_PORT >/dev/null 2>&1; then
    echo "✓ 端口 $TARGET_PORT 已成功监听"
else
    echo "⚠ 端口 $TARGET_PORT 未监听，服务可能启动失败"
fi

# 显示有用的命令提示
echo -e "\n常用命令:"
echo "启动服务: sudo systemctl start 22frp.service"
echo "停止服务: sudo systemctl stop 22frp.service"
echo "重启服务: sudo systemctl restart 22frp.service"
echo "查看日志: sudo journalctl -u 22frp.service -f"
echo "查看状态: sudo systemctl status 22frp.service"
echo "查看端口占用: sudo lsof -i :$TARGET_PORT"