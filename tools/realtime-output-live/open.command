#!/bin/bash
set -euo pipefail
repo_root=$(cd "$(dirname "$0")/../.." && pwd)
control=${REALTIME_NATIVE_SSH_CONTROL:-$repo_root/.superpowers/ssh/cloud.sock}
port=${OUTPUT_LIVE_LOCAL_PORT-18040}
remote_port=${OUTPUT_LIVE_REMOTE_PORT-18040}

fail() {
  printf '%s\n' "$1" >&2
  exit 1
}

for candidate in "$port" "$remote_port"; do
  case "$candidate" in ''|0*|*[!0-9]*|??????*) fail '请使用 1024 至 65535 的十进制端口。';; esac
  ((candidate >= 1024 && candidate <= 65535)) || fail '端口须在 1024 至 65535 之间。'
done

trial=false
if [[ ${1-} == --trial ]]; then
  trial=true
  shift
  if (( $# > 0 )); then
    (( $# == 2 )) && [[ $1 == --device-profile && $2 =~ ^[a-z0-9][a-z0-9_-]{0,39}$ ]] ||
      fail '试用模式仅可指定 --device-profile 和有效的配置名。'
  fi
  app="$repo_root/artifacts/xiaoman-candidate-5829af1/mac/OutputLive.app"
  binary="$app/Contents/MacOS/OutputLive"
  [[ -x "$binary" ]] || fail '请检查试用版归档是否完整。'
  codesign --verify --strict "$app" >/dev/null 2>&1 || fail '试用版签名验证失败。'
  digest=$(shasum -a 256 "$binary" 2>/dev/null) || fail '无法读取试用版程序摘要。'
  [[ ${digest%% *} == 9e336bf93d21a251ef6420a1c759bf96865f2e0b38c17ab3a71e4a91cdce13c3 ]] ||
    fail '试用版程序摘要与归档记录不符。'
else
  "$repo_root/tools/realtime-output-live/build.command"
  binary="$repo_root/.superpowers/realtime-output-live/OutputLive.app/Contents/MacOS/OutputLive"
fi

# SSH can accept a duplicate forward. Keep the per-user lock from probe to cancel.
lock_dir="$HOME/Library/Application Support/FamilyCompanion/ForwardLocks"
lock="$lock_dir/$port.lock"
saved_umask=$(umask)
umask 077
mkdir -p "$lock_dir" 2>/dev/null || fail '无法创建端口锁目录。'
[[ -O "$lock_dir" && ! -L "$lock_dir" && ! -L "$lock" && ( ! -e "$lock" || -f "$lock" ) ]] ||
  fail '端口锁路径不可用。'
{ exec 9>>"$lock"; } 2>/dev/null || fail '无法打开端口锁。'
umask "$saved_umask"
# flock applies to the open file description shared with this shell through fd 9.
python3 -c '
import fcntl, socket, sys
fcntl.flock(9, fcntl.LOCK_EX | fcntl.LOCK_NB)
with socket.socket() as probe:
    probe.bind(("127.0.0.1", int(sys.argv[1])))
' "$port" 2>/dev/null || fail '本地端口不可用，请换一个空闲端口。'

host=ubuntu@82.156.48.111
forward="127.0.0.1:$port:127.0.0.1:$remote_port"
if [[ ! -S "$control" ]]; then
  master=$control
  if [[ -L "$control" ]]; then
    master=$(python3 -c 'import os,sys; print(os.path.realpath(sys.argv[1]))' "$control")
  fi
  [[ ! -e "$master" && ! -L "$master" ]] || fail 'SSH 控制路径已被占用。'
  mkdir -p "$(dirname "$master")" 2>/dev/null || fail '无法创建 SSH 控制目录。'
  ssh -S "$master" -M -f -N "$host" 9>&- 2>/dev/null || fail '无法建立 SSH 连接。'
fi
ssh -S "$control" -O forward -L "$forward" "$host" 9>&- >/dev/null 2>&1 ||
  fail 'SSH 端口转发失败，请检查连接或换一个空闲端口。'
cleanup() {
  ssh -S "$control" -O cancel -L "$forward" "$host" 9>&- >/dev/null 2>&1 || true
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

health=$(curl -q --noproxy '*' --fail --silent --max-time 5 --write-out '\n%{http_code}' \
  "http://127.0.0.1:$port/healthz") || fail '无法连接语音服务。'
[[ $health == *$'\n200' ]] || fail '语音服务健康检查失败。'
backend=$(printf '%s' "${health%$'\n'*}" | python3 -c '
import json, sys
h = json.load(sys.stdin)
if sys.argv[2] == "true" and not (
    h.get("backend") == "go" and h.get("build") == "xiaoman-20261229-5829af1"
    and h.get("ready") is True and h.get("memory_ready") is True
):
    sys.exit(1)
if h.get("backend") == "go":
    print("go")
elif sys.argv[1] == "18032" and h.get("experiment") == "output-asr-live" and not h.get("backend"):
    print("python")
else:
    print("unknown")
' "$remote_port" "$trial" 2>/dev/null) || fail '请检查语音服务版本和就绪状态。'

# An enabled route rejects anonymous requests. This does not verify the user's access.
check_trial_route() {
  local path=$1 feature=$2 status
  status=$(curl -q --noproxy '*' --silent --max-time 5 --output /dev/null \
    --write-out '%{http_code}' "http://127.0.0.1:$port/$path") ||
    fail "${feature}接口检查失败，请检查连接后重试。"
  case "$status" in
    403) return 0;;
    404) fail "${feature}功能未启用，请联系管理员确认试用开关。";;
    *) fail "${feature}接口检查失败，请联系管理员核对服务配置和访问限制。";;
  esac
}
if [[ $trial == true ]]; then
  check_trial_route homework 作业
  check_trial_route reminders 提醒
fi
"$binary" --port "$port" --remote-port "$remote_port" --backend "$backend" "$@" 9>&-
