#!/usr/bin/env bash
set -euo pipefail

# 中文说明：从源机迁移快照生成 AgentTeams 目标端运行目录与 Compose 配置。
# 输入目录必须包含 teams-rooms-inspect.json 以及各数据目录；本脚本不在输出中打印敏感环境变量。

stage_dir=${1:?需要传入源机迁移快照目录}
runtime_root=${2:-/opt/opskeeper/agentteams}
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

if [[ ! -f "$stage_dir/teams-rooms-inspect.json" ]]; then
  echo "缺少 teams-rooms-inspect.json" >&2
  exit 1
fi

mkdir -p \
  "$runtime_root/env" \
  "$runtime_root/config" \
  "$runtime_root/host-share" \
  "$runtime_root/plugin-manager-src"

move_runtime_dir() {
  local source_dir=$1
  local target_dir=$2
  if [[ -d "$target_dir" ]]; then
    return
  fi
  mv "$source_dir" "$target_dir"
}

move_runtime_dir "$stage_dir/agentteams-data" "$runtime_root/data"
move_runtime_dir "$stage_dir/agentteams-plugin-manager-data" "$runtime_root/plugin-manager-data"
move_runtime_dir "$stage_dir/agentteams-manager" "$runtime_root/manager"
move_runtime_dir "$stage_dir/agentteams-dashboard-plugins" "$runtime_root/dashboard-plugins"

if [[ -d "$stage_dir/agentteams-plugin-manager-src" ]]; then
  rsync -a --delete "$stage_dir/agentteams-plugin-manager-src/" "$runtime_root/plugin-manager-src/"
fi
install -m 0644 "$script_dir/plugin-manager.Dockerfile" "$runtime_root/plugin-manager-src/Dockerfile.amd64"

install -m 0600 "$stage_dir/teams-rooms-inspect.json" "$runtime_root/env/source-inspect.json"
install -m 0644 "$stage_dir/agentteams-https-persistent/config.json" "$runtime_root/config/element-public.json"
install -m 0644 "$stage_dir/opskeeper-deploy/agentteams-element-config.json" "$runtime_root/config/element.json"
install -m 0644 "$stage_dir/opskeeper-deploy/agentteams-element-nginx.conf" "$runtime_root/config/element-nginx.conf"

write_env() {
  local container_name=$1
  local output_file=$2
  shift 2

  local temporary_file
  temporary_file=$(mktemp)
  jq -r --arg container_name "/$container_name" \
    '.[] | select(.Name == $container_name) | .Config.Env[] | select(startswith("PATH=") | not)' \
    "$runtime_root/env/source-inspect.json" >"$temporary_file"

  local override
  for override in "$@"; do
    local key=${override%%=*}
    grep -v "^${key}=" "$temporary_file" >"${temporary_file}.next" || true
    mv "${temporary_file}.next" "$temporary_file"
    printf '%s\n' "$override" >>"$temporary_file"
  done

  install -m 0600 "$temporary_file" "$output_file"
  rm -f "$temporary_file"
}

write_env agentteams-controller "$runtime_root/env/controller.env" \
  AGENTTEAMS_WORKSPACE_DIR=/opt/opskeeper/agentteams/manager \
  AGENTTEAMS_HOST_SHARE_DIR=/opt/opskeeper/agentteams/host-share \
  AGENTTEAMS_QWENPAW_WORKER_IMAGE=agentteams-worker-lumos:no-public-20261012-amd64
write_env agentteams-manager "$runtime_root/env/manager.env" \
  AGENTTEAMS_FS_ENDPOINT=http://agentteams-controller:9000 \
  AGENTTEAMS_MATRIX_URL=http://agentteams-controller:6167 \
  AGENTTEAMS_QWENPAW_WORKER_IMAGE=agentteams-worker-lumos:no-public-20261012-amd64
write_env agentteams-dashboard "$runtime_root/env/dashboard.env"
write_env agentteams-plugin-manager "$runtime_root/env/plugin-manager.env"

cat >"$runtime_root/docker-compose.yml" <<'YAML'
# 中文说明：AgentTeams 在 x86_64 目标机上的独立运行单元；边缘 Nginx 由 OpsKeeper 主 Compose 提供。
x-logging: &default-logging
  driver: json-file
  options:
    max-size: "50m"
    max-file: "5"

services:
  agentteams-controller:
    image: agentteams-embedded:20261012-amd64
    platform: linux/amd64
    container_name: agentteams-controller
    restart: unless-stopped
    logging: *default-logging
    env_file: env/controller.env
    ports:
      - "127.0.0.1:18001:8001"
      - "127.0.0.1:18080:6167"
      - "127.0.0.1:18088:8088"
    volumes:
      - ./data:/data
      - ./manager:/root/agentteams-fs/agents/manager
      - /var/run/docker.sock:/var/run/docker.sock
    networks:
      agentteams-net:
        aliases:
          - agentteams-controller

  agentteams-manager:
    image: agentteams-manager-qwenpaw:20261012-amd64
    platform: linux/amd64
    container_name: agentteams-manager
    restart: unless-stopped
    logging: *default-logging
    env_file: env/manager.env
    ports:
      - "127.0.0.1:18888:18799"
    volumes:
      - ./manager:/root/manager-workspace
      - ./host-share:/host-share
    depends_on:
      - agentteams-controller
    networks:
      agentteams-net:
        aliases:
          - agentteams-manager
      opskeeper-opnet: {}

  agentteams-dashboard:
    image: agentteams-dashboard:v1.2.4-20261012-amd64
    platform: linux/amd64
    container_name: agentteams-dashboard
    restart: unless-stopped
    logging: *default-logging
    env_file: env/dashboard.env
    ports:
      - "127.0.0.1:13002:3000"
    volumes:
      - ./dashboard-plugins:/app/public/plugins
    depends_on:
      - agentteams-controller
    networks:
      agentteams-net:
        aliases:
          - agentteams-dashboard

  agentteams-plugin-manager:
    build:
      context: ./plugin-manager-src
      dockerfile: Dockerfile.amd64
    image: agentteams-plugin-manager:20261012-amd64
    container_name: agentteams-plugin-manager
    restart: unless-stopped
    logging: *default-logging
    env_file: env/plugin-manager.env
    ports:
      - "127.0.0.1:18096:8095"
    volumes:
      - ./plugin-manager-data:/var/lib/agentteams-plugin-manager
    networks:
      agentteams-net:
        aliases:
          - agentteams-plugin-manager

  element-web:
    image: dockerproxy.net/vectorim/element-web:v1.11.64
    platform: linux/amd64
    container_name: element-web
    restart: unless-stopped
    logging: *default-logging
    ports:
      - "127.0.0.1:8181:80"
    volumes:
      - ./config/element.json:/app/config.json:ro
      - ./config/element-nginx.conf:/etc/nginx/conf.d/default.conf:ro
    networks:
      - agentteams-net

  element-web-public:
    image: dockerproxy.net/vectorim/element-web:v1.11.64
    platform: linux/amd64
    container_name: element-web-public
    restart: unless-stopped
    logging: *default-logging
    ports:
      - "127.0.0.1:18089:80"
    volumes:
      - ./config/element-public.json:/app/config.json:ro
    networks:
      - agentteams-net

networks:
  agentteams-net:
    name: agentteams-net
    driver: bridge
    ipam:
      config:
        - subnet: 172.19.0.0/16
  opskeeper-opnet:
    name: opskeeper_opnet
    external: true
YAML

chmod 0640 "$runtime_root/docker-compose.yml"
echo "AgentTeams 目标端配置已生成：$runtime_root"
