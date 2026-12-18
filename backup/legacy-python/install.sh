#!/bin/bash
set -e


# 默认值
DEFAULT_PORT="2149"
DEFAULT_NODE_ID="node001"
DEFAULT_NODE_NAME="默认节点"
DEFAULT_PORT_START="55000"
DEFAULT_PORT_END="57500"
TARGET_DIR="/root/22Frp-Agent"
RELEASE_URL="https://github.com/RandomEnch/22Frp-Agent/archive/refs/tags/release.tar.gz"
FRP_DOWNLOAD_URL="https://cloud.22frp.com/f/dyIB/frps"

# Github 镜像站（用于加速 raw.githubusercontent.com 访问 / release 包下载）
GITHUB_MIRRORS=(
    "https://ghfast.top"
    "https://git.yylx.win"
    "https://gh-proxy.com"
    "https://ghfile.geekertao.top"
    "https://gh-proxy.net"
    "https://j.1win.ggff.net"
    "https://ghm.078465.xyz"
    "https://gitproxy.127731.xyz"
    "https://jiashu.1win.eu.org"
    "https://github.tbedu.top"
)

# 网络测试超时（秒）
NET_TIMEOUT=10

log() {
    echo "[$(date +'%Y-%m-%d %H:%M:%S')] $*"
}

format_speed() {
    local bytes_per_sec="${1:-0}"
    if [[ ! "$bytes_per_sec" =~ ^[0-9]+$ ]]; then
        bytes_per_sec=0
    fi

    if [ "$bytes_per_sec" -ge 1073741824 ]; then
        awk -v b="$bytes_per_sec" 'BEGIN{printf "%.2f GB/s", b/1073741824}'
    elif [ "$bytes_per_sec" -ge 1048576 ]; then
        awk -v b="$bytes_per_sec" 'BEGIN{printf "%.2f MB/s", b/1048576}'
    elif [ "$bytes_per_sec" -ge 1024 ]; then
        awk -v b="$bytes_per_sec" 'BEGIN{printf "%.2f KB/s", b/1024}'
    else
        echo "${bytes_per_sec} B/s"
    fi
}

# 自动选择 Github 镜像站（忽略代理设置）
# 输出: 选中的镜像前缀（如 https://ghfast.top），或空字符串表示直连
select_github_mirror() {
    local check_url="https://raw.githubusercontent.com/NapNeko/NapCatQQ/main/package.json"
    local timeout="${NET_TIMEOUT:-10}"

    log "开始网络测试: Github（自动选择镜像站，忽略代理设置）..."

    local best_mirror=""
    local best_speed=0

    # 先测直连
    log "测速: 直连..."
    local out status exit_code speed
    out=$(curl -4 -k -L --connect-timeout "$timeout" --max-time $((timeout * 3)) -o /dev/null -s -w "%{http_code}:%{exitcode}:%{speed_download}" "$check_url" || true)
    status=$(echo "$out" | cut -d: -f1)
    exit_code=$(echo "$out" | cut -d: -f2)
    speed=$(echo "$out" | cut -d: -f3 | cut -d. -f1)

    if [ "$exit_code" = "0" ] && [ "$status" = "200" ]; then
        log "测速: 直连 - $(format_speed "$speed")"
        best_speed=${speed:-0}
        best_mirror=""
    else
        log "直连测试失败或超时（HTTP: $status, exit: $exit_code）"
    fi

    # 测镜像
    for mirror in "${GITHUB_MIRRORS[@]}"; do
        local test_url
        test_url="${mirror}/${check_url}"

        out=$(curl -4 -k -L --connect-timeout "$timeout" --max-time $((timeout * 3)) -o /dev/null -s -w "%{http_code}:%{exitcode}:%{speed_download}" "$test_url" || true)
        status=$(echo "$out" | cut -d: -f1)
        exit_code=$(echo "$out" | cut -d: -f2)
        speed=$(echo "$out" | cut -d: -f3 | cut -d. -f1)

        if [ "$exit_code" != "0" ]; then
            continue
        fi

        if [ "$status" = "200" ]; then
            log "测速: $mirror - $(format_speed "$speed")"
            if [ "${speed:-0}" -gt "$best_speed" ]; then
                best_speed=${speed:-0}
                best_mirror="$mirror"
            fi
        fi
    done

    if [ "$best_speed" -gt 0 ]; then
        if [ -n "$best_mirror" ]; then
            log "测试完成, 将使用最快的 Github 镜像: $best_mirror (速度: $(format_speed "$best_speed"))"
        else
            log "测试完成, 直连速度最快 (速度: $(format_speed "$best_speed")), 将不使用镜像。"
        fi
    else
        log "警告: 无法找到可用的 Github 镜像且直连失败，将继续尝试直连下载。"
        best_mirror=""
    fi

    echo "$best_mirror"
}

# 显示帮助信息
show_help() {
    echo "用法: $0 [选项]"
    echo "选项:"
    echo "  -p, --port PORT              设置服务端口 (默认: $DEFAULT_PORT)"
    echo "  -i, --node-id ID             设置节点ID (默认: $DEFAULT_NODE_ID)"
    echo "  -n, --node-name NAME         设置节点名称 (默认: $DEFAULT_NODE_NAME)"
    echo "  -t, --node-auth-token TOKEN  设置节点鉴权Token (NODE_AUTH_TOKEN)"
    echo "  -s, --port-start PORT_START  设置起始端口 (默认: $DEFAULT_PORT_START)"
    echo "  -e, --port-end PORT_END      设置结束端口 (默认: $DEFAULT_PORT_END)"
    echo "  -y, --non-interactive        非交互模式，使用默认值"
    echo "  -I, --install-deps           自动安装系统依赖（默认不安装）"
    echo "  -h, --help                   显示帮助信息"
    exit 0
}

# 解析命令行参数
parse_args() {
    while [[ $# -gt 0 ]]; do
        case "$1" in
            -p|--port)
                PORT="$2"
                shift 2
                ;;
            -i|--node-id)
                NODE_ID="$2"
                shift 2
                ;;
            -n|--node-name)
                NODE_NAME="$2"
                shift 2
                ;;
            -t|--node-auth-token)
                NODE_AUTH_TOKEN="$2"
                shift 2
                ;;
            -s|--port-start)
                PORT_START="$2"
                shift 2
                ;;
            -e|--port-end)
                PORT_END="$2"
                shift 2
                ;;
            -y|--non-interactive)
                NON_INTERACTIVE=true
                shift
                ;;
            -I|--install-deps)
                INSTALL_DEPS=true
                shift
                ;;
            -h|--help)
                show_help
                ;;
            *)
                echo "未知选项: $1"
                show_help
                exit 1
                ;;
        esac
    done
}

# 检查是否为root用户
check_root() {
    if [ "$(id -u)" -ne 0 ]; then
        echo "错误：请使用root用户运行此脚本"
        exit 1
    fi
}

# 安装必要依赖
install_dependencies() {
    if [ "${INSTALL_DEPS:-false}" != "true" ]; then
        log "跳过自动安装系统依赖（如需自动安装请加参数: --install-deps / -I）"
        return 0
    fi

    log "安装必要依赖..."
    if command -v apt-get &> /dev/null; then
        apt-get update
        apt-get install -y wget tar python3 python3-venv curl
    elif command -v dnf &> /dev/null; then
        dnf install -y wget tar python3 curl
    elif command -v yum &> /dev/null; then
        yum install -y wget tar python3 curl
    else
        log "警告：不支持的包管理器，请手动安装 wget, tar, python3, python3-venv(如需要) 和 curl"
    fi
}

# 下载并解压发布包
download_and_extract() {
    # 若目标目录已存在且看起来已安装完成，则跳过下载/解压（避免覆盖导致 mv 失败）
    if [ -f "$TARGET_DIR/app.py" ] && [ -f "$TARGET_DIR/requirements.txt" ] && [ -d "$TARGET_DIR/core" ] && [ -d "$TARGET_DIR/utils" ] && [ -d "$TARGET_DIR/managers" ]; then
        log "检测到 $TARGET_DIR 已存在且包含核心文件，跳过发布包下载与解压。"
        return 0
    fi

    log "下载发布包..."
    mkdir -p "$TARGET_DIR"
    cd "$TARGET_DIR"

    local github_mirror
    github_mirror="$(select_github_mirror)"

    # 清理旧文件（仅清理本次解压的中间目录，不清空 TARGET_DIR 以避免误删）
    if [ -d "22Frp-Agent-release" ]; then
        log "发现旧版本中间目录 22Frp-Agent-release，正在清理..."
        rm -rf "22Frp-Agent-release"
    fi

    local tar_file="$TARGET_DIR/release.tar.gz"

    # 若 tar.gz 已存在且看起来有效，则跳过下载
    if [ -f "$tar_file" ] && [ -s "$tar_file" ]; then
        if tar -tzf "$tar_file" >/dev/null 2>&1; then
            log "检测到已存在的发布包 $tar_file，且校验通过，跳过下载。"
        else
            log "检测到已存在的发布包 $tar_file 但校验失败，将重新下载。"
            rm -f "$tar_file"
        fi
    fi

    if [ ! -f "$tar_file" ]; then
        local release_url_effective="$RELEASE_URL"
        if [ -n "$github_mirror" ]; then
            release_url_effective="${github_mirror}/${RELEASE_URL}"
            log "使用 Github 镜像下载: $release_url_effective"
        else
            log "使用直连下载: $release_url_effective"
        fi

        if ! wget -4 -O "$tar_file" "$release_url_effective"; then
            if [ -n "$github_mirror" ]; then
                log "镜像下载失败，回退直连重试..."
                wget -4 -O "$tar_file" "$RELEASE_URL" || { log "下载失败"; exit 1; }
            else
                log "下载失败"; exit 1
            fi
        fi
    fi

    tar -xzf "$tar_file" || { log "解压失败"; exit 1; }

    # 移动文件到目标目录
    mv 22Frp-Agent-release/* .
    mv 22Frp-Agent-release/.* . 2>/dev/null || true
    rmdir 22Frp-Agent-release
    rm -f "$tar_file"

    log "发布包已解压到 $TARGET_DIR"
}

# 创建.env文件
create_env_file() {
    echo "创建 .env 配置文件..."
    cd "$TARGET_DIR"
    
    # 如果非交互模式，使用默认值或命令行参数
    if [ "$NON_INTERACTIVE" = true ]; then
        PORT=${PORT:-$DEFAULT_PORT}
        NODE_ID=${NODE_ID:-$DEFAULT_NODE_ID}
        NODE_NAME=${NODE_NAME:-$DEFAULT_NODE_NAME}
        PORT_START=${PORT_START:-$DEFAULT_PORT_START}
        PORT_END=${PORT_END:-$DEFAULT_PORT_END}
    else
        # 交互式输入
        read -p "输入服务端口 [$DEFAULT_PORT]: " input_port
        PORT=${input_port:-$DEFAULT_PORT}
        
        read -p "输入节点ID [$DEFAULT_NODE_ID]: " input_id
        NODE_ID=${input_id:-$DEFAULT_NODE_ID}
        
        read -p "输入节点名称 [$DEFAULT_NODE_NAME]: " input_name
        NODE_NAME=${input_name:-$DEFAULT_NODE_NAME}
        
        read -p "输入起始端口 [$DEFAULT_PORT_START]: " input_start
        PORT_START=${input_start:-$DEFAULT_PORT_START}
        
        read -p "输入结束端口 [$DEFAULT_PORT_END]: " input_end
        PORT_END=${input_end:-$DEFAULT_PORT_END}

        read -p "输入节点鉴权Token [NODE_AUTH_TOKEN]: " input_token
        AUTH_TOKEN=${input_token:-$NODE_AUTH_TOKEN}
    fi

    # 创建.env文件
    cat > .env << EOF
# 服务配置
PORT=$PORT

# 节点配置
NODE_ID=$NODE_ID
NODE_NAME=$NODE_NAME
EOF

    if [ -n "$NODE_AUTH_TOKEN" ]; then
        cat >> .env << EOF
AUTH_TOKEN=$NODE_AUTH_TOKEN
EOF
    fi

    cat >> .env << EOF

# 端口范围
PORT_RANGE_START=$PORT_START
PORT_RANGE_END=$PORT_END

# 日志配置
LOG_LEVEL=INFO
LOG_DIR=logs
LOG_RETENTION_DAYS=7
EOF

    echo ".env 配置文件已创建"
}

# 下载frps
download_frps() {
    echo "下载 frps..."
    mkdir -p "$TARGET_DIR/frp"
    cd "$TARGET_DIR/frp"

    local frps_file="$TARGET_DIR/frp/frps"

    # 若 frps 已存在且可执行且非空，则跳过下载
    if [ -f "$frps_file" ] && [ -s "$frps_file" ] && [ -x "$frps_file" ]; then
        echo "检测到已存在的 frps: $frps_file，跳过下载。"
        return 0
    fi

    # 若存在但不可用（空文件/无执行权限），尝试修复或重新下载
    if [ -f "$frps_file" ]; then
        if [ ! -s "$frps_file" ]; then
            echo "检测到 frps 文件为空，将重新下载。"
            rm -f "$frps_file"
        elif [ ! -x "$frps_file" ]; then
            echo "检测到 frps 无执行权限，尝试添加执行权限。"
            chmod +x "$frps_file" || true
            if [ -x "$frps_file" ]; then
                echo "已修复执行权限，跳过下载。"
                return 0
            fi
            echo "执行权限修复失败，将重新下载。"
            rm -f "$frps_file"
        fi
    fi

    if wget -4 -O "$frps_file" "$FRP_DOWNLOAD_URL"; then
        chmod +x "$frps_file"
        echo "frps 下载成功"
    else
        echo "警告：frps 下载失败，请手动下载并放入 $TARGET_DIR/frp/"
    fi
}

# 设置权限
set_permissions() {
    log "设置文件权限..."
    chown -R root:root "$TARGET_DIR"
    chmod -R 755 "$TARGET_DIR"
    if [ -f "$TARGET_DIR/run.sh" ]; then
        chmod +x "$TARGET_DIR/run.sh" || true
    fi
}

# 从 .env 读取 PORT（如不存在则用默认值）
get_port_from_env() {
    local env_file="$TARGET_DIR/.env"
    local port="$DEFAULT_PORT"

    if [ -f "$env_file" ]; then
        local line
        line=$(grep -E '^PORT=' "$env_file" 2>/dev/null | tail -n1 || true)
        if [ -n "$line" ]; then
            port="${line#PORT=}"
        fi
    fi

    if [[ ! "$port" =~ ^[0-9]+$ ]]; then
        port="$DEFAULT_PORT"
    fi

    echo "$port"
}

# 释放占用端口的进程/服务
free_port() {
    local target_port="$1"

    log "检查端口 $target_port 占用情况..."

    local port_pid
    port_pid=$(lsof -ti :"$target_port" 2>/dev/null | head -n1 || true)

    if [ -z "$port_pid" ]; then
        log "端口 $target_port 未被占用"
        return 0
    fi

    log "端口 $target_port 被进程 PID: $port_pid 占用"
    log "进程信息:"
    ps -p "$port_pid" -o pid,ppid,cmd 2>/dev/null || true

    local service_name=""

    log "查找关联的系统服务..."
    service_name=$(systemctl --no-pager --no-legend list-units --all --type=service 2>/dev/null | \
        grep -E "running|active" | \
        awk '{print $1}' | \
        while read -r svc; do
            local main_pid
            main_pid=$(systemctl show "$svc" --property=MainPID --value 2>/dev/null || true)
            if [ "$main_pid" = "$port_pid" ]; then
                echo "$svc"
                break
            fi
        done)

    if [ -n "$service_name" ]; then
        log "找到相关服务: $service_name"
        log "停止服务: $service_name"
        systemctl stop "$service_name" 2>/dev/null || true

        if [[ "$service_name" == *"22frp"* ]] || [[ "$service_name" == *"frp"* ]]; then
            log "禁用服务: $service_name"
            systemctl disable "$service_name" 2>/dev/null || true
            log "服务 $service_name 已停止并禁用"
        else
            log "已停止其他服务: $service_name（未禁用）"
        fi

        sleep 2
    else
        log "未找到关联的系统服务"
    fi

    # 再次检查
    port_pid=$(lsof -ti :"$target_port" 2>/dev/null | head -n1 || true)
    if [ -n "$port_pid" ]; then
        log "端口仍被占用，尝试终止进程 PID: $port_pid"
        kill "$port_pid" 2>/dev/null || true
        sleep 1
        if ps -p "$port_pid" >/dev/null 2>&1; then
            log "进程仍在运行，强制终止..."
            kill -9 "$port_pid" 2>/dev/null || true
            sleep 1
        fi
        log "进程已终止"
    fi

    if lsof -ti :"$target_port" >/dev/null 2>&1; then
        log "警告：端口 $target_port 仍然被占用，部署可能会失败"
        return 1
    fi

    log "端口 $target_port 已释放"
    return 0
}

# 创建/重建 venv，安装依赖
setup_venv() {
    log "配置Python虚拟环境..."

    if ! command -v python3 &> /dev/null; then
        log "错误：未安装Python3，请先安装Python3"
        exit 1
    fi

    local script_dir="$TARGET_DIR"
    local venv_dir="$script_dir/venv"

    if [ -d "$venv_dir" ]; then
        log "发现已存在的虚拟环境，删除后重新创建..."
        rm -rf "$venv_dir"
    fi

    log "创建虚拟环境到: $venv_dir"
    python3 -m venv "$venv_dir" || {
        log "错误：创建虚拟环境失败"
        log "可能需要安装 python3-venv 包（Debian/Ubuntu: apt-get install python3-venv）"
        exit 1
    }

    log "升级pip..."
    "$venv_dir/bin/pip" install --upgrade pip -i https://pypi.mirrors.ustc.edu.cn/simple/

    if [ -f "$script_dir/requirements.txt" ]; then
        log "安装依赖包..."
        if "$venv_dir/bin/pip" install -i https://pypi.mirrors.ustc.edu.cn/simple/ -r "$script_dir/requirements.txt"; then
            log "依赖安装成功"
        else
            log "警告：依赖安装可能失败，请检查 requirements.txt"
        fi
    else
        log "未找到 requirements.txt，跳过依赖安装"
    fi

    log "虚拟环境配置完成：$venv_dir"
}

# 尝试自动放行端口（适配 firewalld / ufw / iptables / nftables）
# 放行:
# - 服务端口: PORT
# - 端口范围: PORT_START ~ PORT_END
open_firewall_ports() {
    local port="${1:-}"
    local start_port="${2:-}"
    local end_port="${3:-}"

    if [[ ! "$port" =~ ^[0-9]+$ ]]; then
        log "跳过防火墙配置：PORT 非法: $port"
        return 0
    fi
    if [[ ! "$start_port" =~ ^[0-9]+$ ]] || [[ ! "$end_port" =~ ^[0-9]+$ ]]; then
        log "跳过防火墙端口范围配置：PORT_START/PORT_END 非法: $start_port-$end_port"
        start_port=""
        end_port=""
    fi
    if [ -n "$start_port" ] && [ -n "$end_port" ] && [ "$start_port" -gt "$end_port" ]; then
        log "跳过防火墙端口范围配置：起始端口大于结束端口: $start_port-$end_port"
        start_port=""
        end_port=""
    fi

    log "尝试配置防火墙放行端口：$port${start_port:+, 范围: $start_port-$end_port}"

    # 1) firewalld
    if command -v firewall-cmd >/dev/null 2>&1; then
        if firewall-cmd --state >/dev/null 2>&1; then
            log "检测到 firewalld，写入永久规则并立即生效..."
            firewall-cmd --permanent --add-port="${port}/tcp" >/dev/null 2>&1 || true
            if [ -n "$start_port" ] && [ -n "$end_port" ]; then
                firewall-cmd --permanent --add-port="${start_port}-${end_port}/tcp" >/dev/null 2>&1 || true
            fi
            firewall-cmd --reload >/dev/null 2>&1 || true
            log "firewalld 规则已尝试写入（如未生效请检查服务器安全组/云防火墙）"
            return 0
        fi
    fi

    # 2) ufw
    if command -v ufw >/dev/null 2>&1; then
        local ufw_status
        ufw_status=$(ufw status 2>/dev/null | head -n1 || true)
        if echo "$ufw_status" | grep -qi "Status: active"; then
            log "检测到 ufw（active），写入规则..."
            ufw allow "${port}/tcp" >/dev/null 2>&1 || true
            if [ -n "$start_port" ] && [ -n "$end_port" ]; then
                ufw allow "${start_port}:${end_port}/tcp" >/dev/null 2>&1 || true
            fi
            log "ufw 规则已尝试写入"
            return 0
        else
            log "检测到 ufw 但未启用（$ufw_status），跳过 ufw 配置"
        fi
    fi

    # 3) nftables
    if command -v nft >/dev/null 2>&1; then
        if nft list ruleset >/dev/null 2>&1; then
            log "检测到 nftables（仅尝试写入运行时规则，持久化依赖发行版配置）..."
            if ! nft list table inet filter >/dev/null 2>&1; then
                nft add table inet filter >/dev/null 2>&1 || true
            fi
            if ! nft list chain inet filter input >/dev/null 2>&1; then
                nft add chain inet filter input '{ type filter hook input priority 0; policy accept; }' >/dev/null 2>&1 || true
            fi
            nft add rule inet filter input tcp dport "$port" accept >/dev/null 2>&1 || true
            if [ -n "$start_port" ] && [ -n "$end_port" ]; then
                nft add rule inet filter input tcp dport "${start_port}-${end_port}" accept >/dev/null 2>&1 || true
            fi
            log "nftables 规则已尝试写入（可能需要你手动持久化到 /etc/nftables.conf 等）"
            return 0
        fi
    fi

    # 4) iptables
    if command -v iptables >/dev/null 2>&1; then
        log "检测到 iptables，写入规则（尽量持久化）..."
        iptables -C INPUT -p tcp --dport "$port" -j ACCEPT >/dev/null 2>&1 || iptables -I INPUT -p tcp --dport "$port" -j ACCEPT >/dev/null 2>&1 || true
        if [ -n "$start_port" ] && [ -n "$end_port" ]; then
            iptables -C INPUT -p tcp --dport "${start_port}:${end_port}" -j ACCEPT >/dev/null 2>&1 || iptables -I INPUT -p tcp --dport "${start_port}:${end_port}" -j ACCEPT >/dev/null 2>&1 || true
        fi

        if command -v netfilter-persistent >/dev/null 2>&1; then
            netfilter-persistent save >/dev/null 2>&1 || true
            log "已尝试 netfilter-persistent save 持久化规则"
        elif command -v service >/dev/null 2>&1 && service iptables save >/dev/null 2>&1; then
            service iptables save >/dev/null 2>&1 || true
            log "已尝试 service iptables save 持久化规则"
        elif command -v iptables-save >/dev/null 2>&1; then
            local save_path=""
            if [ -d /etc/iptables ]; then
                save_path="/etc/iptables/rules.v4"
            elif [ -d /etc/sysconfig ]; then
                save_path="/etc/sysconfig/iptables"
            fi

            if [ -n "$save_path" ]; then
                iptables-save > "$save_path" 2>/dev/null || true
                log "已尝试写入 iptables 规则到 $save_path"
            else
                log "未找到通用的 iptables 持久化路径，规则可能仅对当前运行时生效"
            fi
        fi

        return 0
    fi

    log "未检测到可用的防火墙管理工具（firewalld/ufw/nft/iptables），跳过端口放行"
    return 0
}

# 写入/更新 systemd 服务并启动
setup_systemd_service() {
    log "创建并部署服务..."

    local script_dir="$TARGET_DIR"
    local venv_dir="$script_dir/venv"

    if [ ! -x "$venv_dir/bin/python" ]; then
        log "错误：未找到虚拟环境Python：$venv_dir/bin/python"
        exit 1
    fi

    # 这里统一用 root 运行，避免 install.sh 必须 sudo + 获取当前用户造成不一致
    local service_user="root"

    if [ -f "/etc/systemd/system/22frp.service" ]; then
        log "发现已存在的服务文件，停止并禁用旧服务..."
        systemctl stop 22frp.service 2>/dev/null || true
        systemctl disable 22frp.service 2>/dev/null || true
    fi

    cat > /etc/systemd/system/22frp.service << EOF
[Unit]
Description=22Frp Service
After=network.target

[Service]
Type=simple
Restart=always
User=${service_user}
WorkingDirectory=${script_dir}
ExecStart=${venv_dir}/bin/python ${script_dir}/app.py
Environment="PATH=${venv_dir}/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
StandardOutput=journal
StandardError=journal

[Install]
WantedBy=multi-user.target
EOF

    log "服务文件已创建"

    systemctl daemon-reload
    systemctl enable 22frp.service
    systemctl start 22frp.service

    log "服务部署完成"

    sleep 2

    log "服务状态："
    systemctl status 22frp.service --no-pager || true

    local target_port
    target_port="$(get_port_from_env)"
    log "检查端口监听情况: $target_port"
    if lsof -ti :"$target_port" >/dev/null 2>&1; then
        log "✓ 端口 $target_port 已成功监听"
    else
        log "⚠ 端口 $target_port 未监听，服务可能启动失败"
    fi

    log "常用命令:"
    log "启动服务: systemctl start 22frp.service"
    log "停止服务: systemctl stop 22frp.service"
    log "重启服务: systemctl restart 22frp.service"
    log "查看日志: journalctl -u 22frp.service -f"
    log "查看状态: systemctl status 22frp.service"
}

# 运行部署（已集成 run.sh 逻辑，无需再调用 run.sh）
run_deployment() {
    log "开始部署..."

    local target_port
    target_port="$(get_port_from_env)"

    free_port "$target_port" || true

    # 防火墙放行：服务端口 + 端口范围
    open_firewall_ports "$PORT" "$PORT_START" "$PORT_END" || true

    setup_venv
    setup_systemd_service
}

# 主函数
main() {
    echo "===== 22Frp-Agent 部署脚本 ====="
    
    # 检查root权限
    check_root
    
    # 解析命令行参数
    parse_args "$@"
    
    # 安装依赖
    install_dependencies
    
    # 下载并解压
    download_and_extract
    
    # 创建.env文件
    create_env_file
    
    # 下载frps
    download_frps
    
    # 设置权限
    set_permissions
    
    # 运行部署脚本
    run_deployment
    
    echo -e "\n===== 部署完成！ ====="
    echo "服务已启动并设置为开机自启"
    echo "查看状态: systemctl status 22frp.service"
    echo "查看日志: journalctl -u 22frp.service -f"
}

# 执行主函数
main "$@"