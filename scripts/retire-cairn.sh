#!/usr/bin/env bash
# T5.3 Cairn retirement gate.
#
#   ./scripts/retire-cairn.sh [--check]         verify only, no changes
#   ./scripts/retire-cairn.sh --apply [--yes]   verify, snapshot, stop sidecar
#                                               and disable legacy host entrypoints
#
# The verification binary (cairn-retire) is read-only. This wrapper handles the
# host-side retirement actions that cannot be done from inside a container.
set -euo pipefail
cd "$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck source=scripts/deploy-lib.sh
. ./scripts/deploy-lib.sh

usage(){
  if [ "$ARTEX_SCRIPT_LANG" = "zh" ]; then
    cat <<'EOF'
用法：
  ./scripts/retire-cairn.sh --check      只校验，不改配置/不停止服务
  ./scripts/retire-cairn.sh --apply [--yes]  校验通过后退役 sidecar 与旧入口

选项：
  --check                    只做迁移完成度和旧入口检查（默认）
  --apply                    校验通过后创建部署快照并执行退役
  --yes, -y                  非交互确认（配合 --apply）
  --allow-missing-evidence   证据 missing/unverified 降级为告警后继续
  --strix-runs-dir DIR       旧 Strix runs 根，用于核对 run 是否全部映射
  --strix-default-project P  无 .cairn-pushed-<pid>.json 标记时的旧项目 id
  --skip-host-checks         不检查/清理旧 systemd 单元、容器、token 文件
  -h, --help                 显示本帮助
EOF
  else
    cat <<'EOF'
Usage:
  ./scripts/retire-cairn.sh --check          verify only, no changes
  ./scripts/retire-cairn.sh --apply [--yes]  verify, snapshot, retire sidecar and legacy entrypoints

Options:
  --check                    verify migration completeness and legacy entrypoints (default)
  --apply                    create a deployment snapshot and retire after verification
  --yes, -y                  non-interactive confirmation (with --apply)
  --allow-missing-evidence   downgrade missing/unverified evidence to warnings
  --strix-runs-dir DIR       legacy Strix runs root, to verify every run is mapped
  --strix-default-project P  legacy project for runs without a .cairn-pushed-<pid>.json marker
  --skip-host-checks         skip legacy systemd units/containers/token-file checks and cleanup
  -h, --help                 show this help
EOF
  fi
}

MODE="check"
YES=0
ALLOW_MISSING=0
SKIP_HOST=0
STRIX_HOST_DIR=""
STRIX_DEFAULT_PROJECT=""

while [ "$#" -gt 0 ]; do
  case "$1" in
    --check) MODE="check" ;;
    --apply) MODE="apply" ;;
    --yes|-y) YES=1 ;;
    --allow-missing-evidence) ALLOW_MISSING=1 ;;
    --skip-host-checks) SKIP_HOST=1 ;;
    --strix-runs-dir)
      [ "$#" -ge 2 ] || die_l "--strix-runs-dir 需要路径" "--strix-runs-dir requires a value"
      STRIX_HOST_DIR="$2"; shift ;;
    --strix-default-project)
      [ "$#" -ge 2 ] || die_l "--strix-default-project 需要项目 id" "--strix-default-project requires a value"
      STRIX_DEFAULT_PROJECT="$2"; shift ;;
    --help|-h) usage; exit 0 ;;
    *) die_l "未知参数：$1（使用 --help 查看用法）" "Unknown option: $1 (use --help for usage)" ;;
  esac
  shift
done

[ -f .env ] || die_l "未找到 .env（请在 Docker 部署目录运行）" "No .env found (run this in the Docker deployment directory)"
[ -f "$COMPOSE_FILE" ] || die_l "未找到 $COMPOSE_FILE" "No $COMPOSE_FILE found"
command -v docker >/dev/null 2>&1 || die_l "未检测到 docker" "Docker not found"

SNAPSHOT_HOST="$PWD/data/cairn/cairn.db"
[ -f "$SNAPSHOT_HOST" ] || die_l "找不到只读 Cairn 快照：$SNAPSHOT_HOST" "Read-only Cairn snapshot not found: $SNAPSHOT_HOST"
REPORT_DIR="$PWD/data/cairn/retire"
mkdir -p "$REPORT_DIR"
STAMP="$(date +%Y%m%d-%H%M%S)"
REPORT_NAME="report-${STAMP}-$$.json"
REPORT_HOST="$REPORT_DIR/$REPORT_NAME"
REPORT_CONTAINER="/app/data/cairn/retire/$REPORT_NAME"
HOST_LOG="$REPORT_DIR/host-${STAMP}-$$.log"
: > "$HOST_LOG"

log_host(){
  printf '[%s] %s\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$*" | tee -a "$HOST_LOG"
}

env_remove(){
  local key="$1" file="$2"
  [ -f "$file" ] || return 0
  local tmp="${file}.retire.tmp.$$"
  grep -v -E "^${key}=" "$file" > "$tmp" || true
  chmod 600 "$tmp" 2>/dev/null || true
  mv -f "$tmp" "$file"
}

run_verify(){
  local mounts=(-v "$PWD/data/cairn:/cairn-snapshot:ro")
  local args=(-snapshot /cairn-snapshot/cairn.db -data /app/data -report "$REPORT_CONTAINER")
  if [ -n "$STRIX_HOST_DIR" ]; then
    local abs_strix
    abs_strix="$(cd "$STRIX_HOST_DIR" && pwd)"
    mounts+=(-v "$abs_strix:/legacy-strix:ro")
    args+=(-strix-runs-dir /legacy-strix)
    if [ -n "$STRIX_DEFAULT_PROJECT" ]; then
      args+=(-strix-default-project "$STRIX_DEFAULT_PROJECT")
    fi
  fi
  if [ "$ALLOW_MISSING" = "1" ]; then
    args+=(-allow-missing-evidence)
  fi
  local rc=0
  docker compose -f "$COMPOSE_FILE" run --rm --entrypoint /app/cairn-retire \
    "${mounts[@]}" artex "${args[@]}" >/dev/null || rc=$?
  return "$rc"
}

# ── legacy host entrypoints ────────────────────────────────────────────────
LEGACY_UNITS=(
  cairn.service
  cairn-dispatch.service
  cairn-controller-tick.service
  cairn-controller-tick.timer
  cairn-egress.service
  cairn-egress-firewall.service
  cairn-dnsfilter.service
)
LEGACY_TOKEN_FILES=(
  /var/lib/cairn/.config/cairn+strix/api.token
  /root/.config/cairn+strix/api.token
  /home/cairn/.config/cairn+strix/api.token
)

HOST_ISSUES=0
HOST_WARNINGS=0

systemd_available(){
  command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]
}

legacy_containers(){
  docker ps -a --format '{{.Names}}' 2>/dev/null | sed -n -E '/^(cairn-server|cairn-dispatcher|cairn-dispatch-.+)$/p' || true
}

check_listeners(){
  local port="$1" found=0
  if command -v ss >/dev/null 2>&1; then
    if ss -H -ltn 2>/dev/null | awk '{print $4}' | grep -Eq "[:.]${port}$"; then
      found=1
    fi
  elif command -v lsof >/dev/null 2>&1; then
    if lsof -nP -iTCP:"$port" -sTCP:LISTEN 2>/dev/null | sed -n '2,$p' | grep -q .; then
      found=1
    fi
  fi
  [ "$found" = "0" ] || {
    log_host "存在旧的本地监听端口 :$port（请人工确认是否为旧 Cairn 入口）"
    HOST_WARNINGS=$((HOST_WARNINGS + 1))
  }
}

host_check(){
  if [ "$SKIP_HOST" = "1" ]; then
    log_host "已跳过主机旧入口检查"
    return 0
  fi
  if systemd_available; then
    local unit
    for unit in "${LEGACY_UNITS[@]}"; do
      if systemctl is-active --quiet "$unit" 2>/dev/null; then
        log_host "旧 systemd 单元仍在运行：$unit"
        HOST_ISSUES=$((HOST_ISSUES + 1))
      fi
      if systemctl is-enabled --quiet "$unit" 2>/dev/null; then
        log_host "旧 systemd 单元仍处于启用状态：$unit"
        HOST_ISSUES=$((HOST_ISSUES + 1))
      fi
    done
  else
    log_host "未检测到运行中的 systemd，跳过旧单元检查"
  fi
  local name
  while IFS= read -r name; do
    [ -n "$name" ] || continue
    log_host "旧 Cairn 容器仍存在：$name"
    HOST_ISSUES=$((HOST_ISSUES + 1))
  done <<EOF
$(legacy_containers)
EOF
  local tf
  for tf in "${LEGACY_TOKEN_FILES[@]}"; do
    if [ -e "$tf" ]; then
      log_host "旧 Cairn token 文件仍存在：$tf"
      HOST_ISSUES=$((HOST_ISSUES + 1))
    fi
  done
  local cfg
  for cfg in /data/cairn+strix/dispatch.yaml /root/.config/cairn+strix/dispatch.yaml; do
    if [ -e "$cfg" ]; then
      log_host "旧配置仍存在（请确认备份后人工清理）：$cfg"
      HOST_WARNINGS=$((HOST_WARNINGS + 1))
    fi
  done
  local port
  for port in 8000 8899 5353; do
    check_listeners "$port"
  done
}

host_cleanup(){
  if [ "$SKIP_HOST" = "1" ]; then
    log_host "已跳过主机旧入口清理"
    return 0
  fi
  if systemd_available; then
    local unit
    for unit in "${LEGACY_UNITS[@]}"; do
      if systemctl is-active --quiet "$unit" 2>/dev/null || systemctl is-enabled --quiet "$unit" 2>/dev/null; then
        if [ "$(id -u)" = "0" ]; then
          systemctl stop "$unit" >/dev/null 2>&1 || true
          systemctl disable "$unit" >/dev/null 2>&1 || true
          log_host "已停止并禁用旧 systemd 单元：$unit"
        else
          log_host "没有 root 权限，无法停止/禁用 $unit；请用 sudo 重试或人工处理"
        fi
      fi
    done
  fi
  local name
  while IFS= read -r name; do
    [ -n "$name" ] || continue
    docker rm -f "$name" >/dev/null 2>&1 || true
    log_host "已移除旧 Cairn 容器：$name"
  done <<EOF
$(legacy_containers)
EOF
  local tf
  for tf in "${LEGACY_TOKEN_FILES[@]}"; do
    if [ -e "$tf" ]; then
      rm -f "$tf" 2>/dev/null || true
      log_host "已删除旧 Cairn token 文件：$tf"
    fi
  done
}

# ── verification ───────────────────────────────────────────────────────────
info_l "运行 Cairn 迁移完成度校验（只读）…" "Verifying Cairn migration completeness (read-only)..."
verify_rc=0
run_verify || verify_rc=$?
if [ -f "$REPORT_HOST" ]; then
  info_l "校验报告：$REPORT_HOST" "Verification report: $REPORT_HOST"
fi
if [ "$verify_rc" != "0" ]; then
  die_l "迁移校验未通过；未修改任何配置或服务。请查看上方输出与报告。" "Migration verification failed; nothing was changed. See the output and report above."
fi

host_check
if [ "$MODE" = "check" ]; then
  if [ "$HOST_ISSUES" -gt 0 ]; then
    log_host "检查结果：仍有旧入口/旧凭据需要处理（见上）"
    exit 1
  fi
  if [ "$SKIP_HOST" = "1" ]; then
    log_host "检查结果：迁移校验通过（主机旧入口检查已跳过），可以执行 --apply 退役"
  else
    log_host "检查结果：迁移校验通过，旧入口检查通过，可以执行 --apply 退役"
  fi
  exit 0
fi

if [ "$YES" != "1" ] && [ "${ARTEX_NONINTERACTIVE:-0}" != "1" ]; then
  if [ -t 0 ]; then
    is_yes "$(ask_l '确认创建快照并退役旧入口? (y/n)' 'Create snapshot and retire legacy entrypoints? (y/n)' n)" \
      || die_l "已取消" "Cancelled"
  else
    die_l "非交互执行需要 --yes" "Non-interactive use requires --yes"
  fi
fi

before_snapshot="$(cat "${DEPLOY_STATE_DIR}/latest" 2>/dev/null || true)"
if ! create_deploy_snapshot "cairn-retire" 0 >/dev/null; then
  die_l "创建部署快照失败，已中止" "Failed to create deployment snapshot; aborted"
fi
snap_id="$(cat "${DEPLOY_STATE_DIR}/latest" 2>/dev/null || true)"
if [ -z "$snap_id" ] || [ "$snap_id" = "$before_snapshot" ]; then
  die_l "未能确认新的部署快照，已中止" "Could not confirm a new deployment snapshot; aborted"
fi
log_host "已创建退役前部署快照：$snap_id"

host_cleanup

# Stop and remove the migration-only sidecar; its snapshot/evidence are kept.
docker compose -f "$COMPOSE_FILE" --profile cairn-migrate rm -sf cairn-sidecar >/dev/null 2>&1 || true
log_host "已停止并移除 cairn-sidecar 容器（保留 data/cairn 快照与导入证据）"

env_set CAIRN_MIGRATION_ENABLED "false" .env
env_remove CAIRN_SIDECAR_TOKEN .env
log_host "已设置 CAIRN_MIGRATION_ENABLED=false 并移除 CAIRN_SIDECAR_TOKEN"

# Post-check: unit/container/token-file cleanup must have actually succeeded.
HOST_ISSUES=0
HOST_WARNINGS=0
host_check
sidecar_left="$(docker compose -f "$COMPOSE_FILE" --profile cairn-migrate ps -a -q cairn-sidecar 2>/dev/null || true)"
if [ -n "$sidecar_left" ]; then
  log_host "cairn-sidecar 容器仍然存在：$sidecar_left"
  HOST_ISSUES=$((HOST_ISSUES + 1))
fi
stray_sidecars="$(docker ps -a --format '{{.Names}}' 2>/dev/null | grep -E '(^|-)cairn-sidecar($|-)' || true)"
if [ -n "$stray_sidecars" ]; then
  log_host "仍存在未清理的 cairn-sidecar 容器：$stray_sidecars"
  HOST_ISSUES=$((HOST_ISSUES + 1))
fi
if [ "$(env_get CAIRN_MIGRATION_ENABLED .env)" != "false" ] || [ -n "$(env_get CAIRN_SIDECAR_TOKEN .env)" ]; then
  log_host ".env 未成功切换到退役状态"
  HOST_ISSUES=$((HOST_ISSUES + 1))
fi
if [ "$HOST_ISSUES" -gt 0 ]; then
  die_l "退役未完全完成；旧入口仍存在（详见 $HOST_LOG）。部署快照：$snap_id；如需回滚请使用 ./update.sh --rollback $snap_id" \
        "Retirement incomplete; legacy entrypoints remain (see $HOST_LOG). Deployment snapshot: $snap_id; rollback with ./update.sh --rollback $snap_id"
fi
if [ "$SKIP_HOST" = "1" ]; then
  ok_l "Cairn 退役完成：sidecar 已下线（主机旧入口检查已跳过）。快照=$snap_id 报告=$REPORT_HOST" \
       "Cairn retirement complete: sidecar stopped (host legacy checks skipped). snapshot=$snap_id report=$REPORT_HOST"
else
  ok_l "Cairn 退役完成：sidecar 已下线，旧入口检查通过。快照=$snap_id 报告=$REPORT_HOST" \
       "Cairn retirement complete: sidecar stopped, legacy checks passed. snapshot=$snap_id report=$REPORT_HOST"
fi
info_l "回滚部署：./update.sh --rollback $snap_id；迁移前 ARTEX 数据备份仍用于数据级回滚。" \
       "Rollback deployment: ./update.sh --rollback $snap_id; the pre-migration ARTEX backup remains the data-level rollback."
