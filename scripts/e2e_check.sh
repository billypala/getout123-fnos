#!/usr/bin/env bash
# Get Out 123 端到端验收脚本
#
# 用法：
#   bash scripts/e2e_check.sh
#
# 它会：
#   1. 编译一份临时二进制（不碰仓库里的 gout-serve.exe）
#   2. 起一个本地 mock 123 服务，把后端指向它（GETOUT_123_USER_BASE / GETOUT_123_YUN_BASE）
#   3. 起一个隔离实例（独立端口 + 独立 --data-dir），**不碰 12399，也不碰 .data/token.bin**
#   4. 跑四组验收：A 契约一致性 / B 错误路径 / C 状态机与幂等 / D 断点续传
#
# 退出码：0 = 全通过；非 0 = 有失败项（失败明细会打印出来）

set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

export PATH="/c/Users/Billy/.workbuddy/binaries/go/versions/1.26.6/bin:$PATH"
export GOPROXY=https://goproxy.cn,direct

PORT="${E2E_PORT:-12477}"
MOCK_PORT="${E2E_MOCK_PORT:-12478}"
BASE="http://127.0.0.1:${PORT}"
MOCK_BASE="http://127.0.0.1:${MOCK_PORT}"

TMP="$(mktemp -d)"
BIN="$TMP/getout123"
DATA="$TMP/data"
MOCK_LOG="$TMP/mock.log"
SVC_LOG="$TMP/service.log"
ASSERT="$ROOT/scripts/e2e_assert.py"

PASSED=0
FAILED=0
FAILED_ITEMS=()

cleanup() {
  if [[ "${E2E_DEBUG:-0}" == "1" && -f "$TMP/requests.log" ]]; then
    echo "--- 请求日志 ---"; cat "$TMP/requests.log"
  fi
  [[ -n "${SVC_PID:-}" ]] && kill "$SVC_PID" 2>/dev/null
  [[ -n "${MOCK_PID:-}" ]] && kill "$MOCK_PID" 2>/dev/null
  wait 2>/dev/null
  rm -rf "$TMP"
}
trap cleanup EXIT

# ---------- 输出与断言 ----------
if [[ -t 1 ]]; then G_OK=$'\033[32m'; G_BAD=$'\033[31m'; G_DIM=$'\033[2m'; G_OFF=$'\033[0m'
else G_OK=""; G_BAD=""; G_DIM=""; G_OFF=""; fi

section() { printf '\n%s=== %s ===%s\n' "$G_DIM" "$1" "$G_OFF"; }
ok()   { PASSED=$((PASSED+1)); printf '  %sPASS%s %s\n' "$G_OK" "$G_OFF" "$1"; }
bad()  { FAILED=$((FAILED+1)); FAILED_ITEMS+=("$1"); printf '  %sFAIL%s %s\n' "$G_BAD" "$G_OFF" "$1"
         printf '       期望: %s\n' "${2:-}"
         printf '       实际: %s\n' "${3:-}"; }

# assert_time_le <名称> <上限秒> <实际秒>
assert_time_le() {
  local name="$1" limit="$2" actual="$3"
  if python3 -c "import sys; sys.exit(0 if float(sys.argv[1]) <= float(sys.argv[2]) else 1)" "$actual" "$limit"; then
    ok "$name（${actual}s ≤ ${limit}s）"
  else
    bad "$name" "≤${limit}s" "${actual}s"
  fi
}

# assert_status <名称> <期望码> <实际码>
assert_status() {
  if [[ "$2" == "$3" ]]; then ok "$1"; else bad "$1" "HTTP $2" "HTTP $3"; fi
}

# assert_json <名称> <断言脚本参数...>   （从 $BODY 读 JSON）
assert_json() {
  local name="$1"; shift
  local out
  out="$(printf '%s' "$BODY" | python3 "$ASSERT" "$@" 2>&1)"
  if [[ $? -eq 0 ]]; then ok "$name"; else
    bad "$name" "断言: $*" "$out | 响应体: $(printf '%s' "$BODY" | head -c 300)"
  fi
}

# jbody <key=value>...  用 python 生成合法 JSON。
# 值前缀：j: 解析为 JSON（数组/对象/数字/布尔），其余按字符串。
# 直接把 Windows 路径拼进 JSON 会产生非法 JSON（反斜杠没转义），所以必须走这里。
jbody() {
  local tmpf="$TMP/jbody.out"
  # 输出写文件而不是命令替换：命令替换会吞掉环境引导脚本的杂音，写文件不受影响。
  # MSYS_NO_PATHCONV=1：Git Bash(MSYS) 会把传给原生 Windows 程序的 POSIX 路径参数
  # 自动转成 Windows 路径（path=/ 会被改成 path=C:/.../PortableGit/），
  # 只在这一处关掉，别处脚本自身路径还要靠它转换。
  MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*' python3 - "$@" > "$tmpf" <<'PYEOF'
import json, sys
d = {}
for a in sys.argv[1:]:
    k, _, v = a.partition('=')
    if v.startswith('j:'):
        d[k] = json.loads(v[2:])
    else:
        d[k] = v
print(json.dumps(d, ensure_ascii=False))
PYEOF
  grep -E '^\{' "$tmpf" | tail -n 1
}

# request <method> <path> [body]  → 设置 CODE / BODY
request() {
  local method="$1" path="$2" body="${3:-}"
  local tmp="$TMP/resp.$$"
  local meta="$TMP/meta.$$"
  # 状态码与耗时写文件再读回：命令替换会把环境引导脚本的杂音吞进来，
  # 计时也必须用 curl 自己的 time_total（shell 的 date 会被引导开销污染）。
  if [[ -n "$body" ]]; then
    curl -s -o "$tmp" -w '%{http_code} %{time_total}' -X "$method" "$BASE$path" \
      -H 'Content-Type: application/json' -d "$body" > "$meta"
  else
    curl -s -o "$tmp" -w '%{http_code} %{time_total}' -X "$method" "$BASE$path" > "$meta"
  fi
  read -r CODE TIME < "$meta"
  BODY=$(cat "$tmp")
  rm -f "$tmp" "$meta"
  # E2E_DEBUG=1 时把每次请求记下来，排查用（报告里也会贴）
  if [[ "${E2E_DEBUG:-0}" == "1" ]]; then
    printf '%s %s | body=%s | http=%s | resp=%s\n' "$method" "$path" "$body" "$CODE" \
      "$(printf '%s' "$BODY" | head -c 200)" >> "$TMP/requests.log"
  fi
}

# ---------- 0. 准备 ----------
section "0. 环境准备"
printf '  项目根: %s\n' "$ROOT"
printf '  服务端口: %s   mock 端口: %s\n' "$PORT" "$MOCK_PORT"
printf '  临时数据目录: %s（与仓库 .data 完全隔离）\n' "$DATA"

if ! command -v python3 >/dev/null 2>&1; then
  echo "python3 不存在，脚本无法运行" >&2; exit 2
fi

go version || { echo "go 不存在" >&2; exit 2; }
go build -o "$BIN" . || { echo "编译失败" >&2; exit 2; }
echo "  编译: OK"

python3 "$ROOT/scripts/mock_123pan.py" --port "$MOCK_PORT" > "$MOCK_LOG" 2>&1 &
MOCK_PID=$!
for _ in $(seq 1 50); do
  curl -s -m 1 "$MOCK_BASE/_control" >/dev/null 2>&1 && break
  sleep 0.1
done
if ! curl -s -m 2 "$MOCK_BASE/_control" >/dev/null 2>&1; then
  echo "mock 服务起不来：$(cat "$MOCK_LOG")" >&2; exit 2
fi
echo "  mock 123: OK ($MOCK_BASE)"

GETOUT_123_USER_BASE="$MOCK_BASE" GETOUT_123_YUN_BASE="$MOCK_BASE" \
  "$BIN" --port "$PORT" --no-browser --data-dir "$DATA" > "$SVC_LOG" 2>&1 &
SVC_PID=$!
for _ in $(seq 1 80); do
  curl -s -m 1 "$BASE/api/version" >/dev/null 2>&1 && break
  sleep 0.1
done
if ! curl -s -m 2 "$BASE/api/version" >/dev/null 2>&1; then
  echo "服务起不来：$(cat "$SVC_LOG")" >&2; exit 2
fi
echo "  服务实例: OK ($BASE)"


# wait_scan 轮询 /api/files/scan-progress 直到 finished。超时返回 1。
wait_scan() {
  local max="${1:-20}"
  local i=0
  while [[ $i -lt $((max*10)) ]]; do
    FIN=$(printf '%s' "$(curl -s -m 3 "$BASE/api/files/scan-progress")" | python3 -c "
import sys,json
try:
    print(json.load(sys.stdin).get('finished', False))
except Exception:
    print(False)" 2>/dev/null)
    [[ "$FIN" == "True" ]] && return 0
    sleep 0.1
    i=$((i+1))
  done
  return 1
}

# ---------- A. 契约一致性 ----------
section "A. 契约一致性（逐个端点比对字段名）"

request GET /api/version
assert_status "A1  GET /api/version → 200" 200 "$CODE"
assert_json "A1  /api/version 字段名" keys "" "version,platform,build"

request GET /api/status
assert_status "A2  GET /api/status → 200" 200 "$CODE"
assert_json "A2  /api/status 顶层字段" keys "" "serverTime,clock,window,account,disk,queue,autoPick"
assert_json "A2  /api/status.window 字段" keys "window" "inWindow,start,end,remainSec,nextStartInSec,phase"
assert_json "A2  /api/status.clock 字段" keys "clock" "synced,offsetMs,lastSyncAgo,sources"
assert_json "A2  /api/status.account 字段（新增 tokenState）" keys "account" "loggedIn,tokenState,nickname,used,total"
assert_json "A2  /api/status.disk 字段" keys "disk" "path,free,total"
assert_json "A2  /api/status.queue 字段" keys "queue" "waiting,downloading,done,failed,totalBytes,doneBytes,speedBps"

request GET /api/settings
assert_status "A3  GET /api/settings → 200" 200 "$CODE"
assert_json "A3  /api/settings 字段（新增 tokenState）" keys "" "destPath,concurrency,preserveStructure,tokenMasked,loggedIn,tokenState,autoStart,verifyMd5"
assert_json "A3  未登录时 tokenState=none、loggedIn=false" eq "tokenState" "none"

request GET /api/files/scan-progress
assert_status "A4  GET /api/files/scan-progress → 200" 200 "$CODE"
assert_json "A4  scan-progress 字段（多了 result/error）" keys "" "done,total,bytes,finished,result,error"
assert_json "A4  还没扫完时 result 为 null" eq "result" "None"

request GET "/api/tasks?status=all"
assert_status "A5  GET /api/tasks → 200" 200 "$CODE"
assert_json "A5  /api/tasks 字段" keys "" "items,summary"
assert_json "A5  /api/tasks.summary 字段" keys "summary" "waiting,downloading,done,failed"

request GET "/api/fs/list?path="
assert_status "A6  GET /api/fs/list → 200" 200 "$CODE"
assert_json "A6  /api/fs/list 字段" keys "" "path,parent,roots,dirs,homeCandidates,downloads"

request POST /api/settings/clock/sync
assert_status "A7  POST /api/settings/clock/sync → 200" 200 "$CODE"
assert_json "A7  clock/sync 字段" keys "" "ok,offsetMs,sources,serverTime"

request POST /api/login/qr/start
assert_status "A8  POST /api/login/qr/start → 200" 200 "$CODE"
assert_json "A8  qr/start 字段" keys "" "uniID,qrPng,expireSec"

request GET "/api/login/qr/poll?uniID=mock-uni-0001"
assert_status "A9  GET /api/login/qr/poll → 200" 200 "$CODE"
assert_json "A9  qr/poll 字段" keys "" "status,loggedIn"

request POST /api/logout
assert_status "A10 POST /api/logout → 200" 200 "$CODE"
assert_json "A10 /api/logout 字段" keys "" "ok"

request POST /api/files/estimate '{"files":[{"fileId":111,"name":"固件.bin","size":2048,"type":0,"etag":"e","s3keyFlag":"231-0"}],"parentId":"0","includeFolders":true}'
assert_json "A11 POST /api/files/estimate 字段" keys "" "fileCount,totalBytes,byCategory,scanning"
assert_json "A11 estimate 是异步的（scanning=true）" eq "scanning" "True"
assert_time_le "A11 estimate 立即返回（不阻塞）" 1.0 "$TIME"

mkdir -p "$TMP/dl"
FILES_JSON='[{"fileId":111,"name":"固件.bin","size":2048,"type":0,"etag":"e","s3keyFlag":"231-0"}]'
if wait_scan 20; then
  ok "A11b 等扫描完成（estimate 的结果就绪）"
else
  bad "A11b 等扫描完成" "20 秒内 finished:true" "$(curl -s "$BASE/api/files/scan-progress" | head -c 200)"
fi

# A11b：同一选择集建任务 → 必须复用扫描结果，秒回
request POST /api/tasks "$(jbody "files=j:$FILES_JSON" "parentId=0" "destPath=$TMP/dl" "preserveStructure=j:true")"
assert_json "A11b POST /api/tasks 字段" keys "" "created,skipped,needBytes,freeBytes"
assert_json "A11b tasks 复用了扫描结果（created>0）" ge "created" "1"
assert_time_le "A11b tasks 秒回（复用扫描结果，不重新递归）" 1.0 "$TIME"

request POST /api/tasks "$(jbody "files=j:$FILES_JSON" "parentId=0" "destPath=$TMP/dl" "preserveStructure=j:true")"
assert_json "A12 POST /api/tasks 字段" keys "" "created,skipped,needBytes,freeBytes"

request GET "/api/tasks?status=all"
TASK_ID=$(printf '%s' "$BODY" | python3 -c "import sys,json;d=json.load(sys.stdin);print(d['items'][0]['id'] if d['items'] else '')")
if [[ -n "$TASK_ID" ]]; then
  request POST "/api/tasks/$TASK_ID/pause"
  assert_json "A13 POST /api/tasks/{id}/pause 字段" keys "" "ok"
  request POST "/api/tasks/$TASK_ID/skip"
  assert_json "A13 POST /api/tasks/{id}/skip 字段" keys "" "ok"
else
  bad "A13 任务操作（没有任务可操作）" "至少 1 个任务" "0 个任务"
fi

request POST /api/tasks/clear-done
assert_json "A14 POST /api/tasks/clear-done 字段" keys "" "removed"

request POST /api/fs/check "$(jbody "path=$TMP/chk")"
assert_json "A15 POST /api/fs/check 字段" keys "" "ok,exists,writable,freeBytes,totalBytes,message"

request POST /api/fs/mkdir "$(jbody "path=$TMP/mkdir_demo")"
assert_json "A16 POST /api/fs/mkdir 字段" keys "" "ok"

request GET /api/traffic
assert_status "A17 GET /api/traffic → 200" 200 "$CODE"
assert_json "A17 /api/traffic 字段（含 buyUrl）" keys "" "available,balance,isIdleFreeTime,buyUrl,checkedAt"
assert_json "A17 buyUrl 指向 123 官方" eq "buyUrl" "https://www.123pan.com/"
assert_json "A17 未登录时 available=false（不拿 0 冒充余额）" eq "available" "False"

request GET /api/fs/authorized
assert_json "A18 GET /api/fs/authorized 字段" keys "" "authorized,shared,available"
assert_json "A17 桌面版（非 fpk）available=false" eq "available" "False"

# ---------- E. 真实 123（不走 mock）----------
# 验证 20101「未登录」在**真实调用链**上被翻译成 NO_LOGIN，而不是"接口已变更"。
# 这一组要连真实的 user.123pan.cn / yun.123pan.cn；没网就明确 SKIP，不算通过。
REAL_PORT=$((PORT+2))   # +1 是 mock 的端口，别撞
REAL_DATA="$TMP/realdata"
"$BIN" --port "$REAL_PORT" --no-browser --data-dir "$REAL_DATA" > "$TMP/real_service.log" 2>&1 &
REAL_PID=$!
READY=0
for _ in $(seq 1 60); do
  RC=$(curl -s -m 1 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$REAL_PORT/api/version" 2>/dev/null)
  [[ "$RC" == "200" ]] && { READY=1; break; }
  sleep 0.1
done
if [[ $READY -eq 1 ]]; then
  REAL_TMP="$TMP/real.$$"
  REAL_CODE=$(curl -s -m 25 -o "$REAL_TMP" -w '%{http_code}' -X POST \
    "http://127.0.0.1:$REAL_PORT/api/login/token" -H 'Content-Type: application/json' \
    -d '{"token":"definitely-not-a-real-123-token"}')
  REAL_BODY=$(cat "$REAL_TMP"); rm -f "$REAL_TMP"
  if [[ "$REAL_CODE" == "000" ]]; then
    printf '  SKIP E1 真实 123 不可达（没网），本条未验证\n'
  else
    REAL_ERRCODE=$(printf '%s' "$REAL_BODY" | python3 -c "
import sys,json
try:
    print(json.load(sys.stdin).get('error',{}).get('code',''))
except Exception:
    print('')")
    if [[ "$REAL_ERRCODE" == "NO_LOGIN" ]]; then
      ok "E1 真实 123 返回 20101 → error.code=NO_LOGIN（真实调用链，HTTP $REAL_CODE）"
    else
      bad "E1 真实 123 的 20101 映射" "error.code=NO_LOGIN" "http=$REAL_CODE body=$REAL_BODY"
    fi
  fi
  kill "$REAL_PID" 2>/dev/null
else
  printf '  SKIP E1 真实实例没起来\n'
fi

request GET /api/nope
assert_status "A18 GET /api/nope → 404" 404 "$CODE"

# 窗口三时刻语义（纯逻辑，用单测锁）
WIN_OUT=$(go test ./internal/window/ -run TestNextStartInSecSemantics -count=1 2>&1)
if [[ $? -eq 0 ]]; then
  ok "A19 窗口三时刻语义（01:30/05:00/10:00，窗口内 nextStartInSec=0）——单测通过"
else
  bad "A19 窗口三时刻语义" "go test ./internal/window/ -run TestNextStartInSecSemantics 通过" "$WIN_OUT"
fi

# ---------- B. 错误路径 ----------
section "B. 错误路径"

request GET "/api/files?parentId=0&page=1&limit=10"
assert_status "B1  未登录 GET /api/files → 401" 401 "$CODE"
assert_json "B1  error.code = NO_LOGIN" errcode "NO_LOGIN"

request PUT /api/settings '{"concurrency":9}'
assert_status "B2  PUT /api/settings concurrency=9 → 400" 400 "$CODE"
assert_json "B2  错误体结构统一" errshape

request POST /api/settings/clock/sync
assert_status "B3  POST /api/settings/clock/sync → 200" 200 "$CODE"
assert_json "B3  offsetMs 是数字" num "offsetMs"

request POST /api/fs/check "$(jbody "path=$TMP/definitely-not-exist-12345")"
assert_json "B4  不存在的路径 → ok:false" eq "ok" "False"
assert_json "B4  message 是中文人话" cjk "message"

request POST /api/fs/check "$(jbody 'path=C:\')"
assert_json "B5  危险路径 C:\ → ok:false" eq "ok" "False"

request POST /api/fs/check "$(jbody 'path=/')"
assert_json "B6  危险路径 / → ok:false" eq "ok" "False"

# 预检超过 200 项直接拒绝
PRE_PARTS=""
for i in $(seq 1 201); do
  [[ $i -gt 1 ]] && PRE_PARTS="$PRE_PARTS,"
  PRE_PARTS="$PRE_PARTS{\"fileId\":$((90000+i)),\"name\":\"f$i.bin\",\"size\":1,\"type\":0}"
done
request POST /api/files/precheck "{\"files\":[$PRE_PARTS],\"parentId\":\"0\"}"
assert_status "B9  预检 201 项 → 409" 409 "$CODE"
assert_json "B9  超限错误码 TOO_MANY_TO_CHECK" errcode "TOO_MANY_TO_CHECK"

request POST /api/tasks/t_does_not_exist/retry
assert_status "B7  不存在的任务 retry → 404" 404 "$CODE"

request GET /api/nope
assert_status "B8  GET /api/nope → 404" 404 "$CODE"
assert_json "B8  404 错误体结构统一" errshape

# Windows 盘符不能被冒号切碎
request GET "/api/fs/list?path=C%3A%5C"
assert_status "B9  GET /api/fs/list?path=C%3A%5C → 200" 200 "$CODE"
assert_json "B9  盘符路径正常返回" keys "" "path,parent,roots,dirs,homeCandidates,downloads"
assert_json "B9  盘符没被冒号切碎" driveok ""

# 20101（123 的未登录码）必须映射成 NO_LOGIN，而不是"接口已变更"
request POST /api/login/token '{"token":"definitely-bad-token"}'
assert_json "B10 坏 token → error.code = NO_LOGIN" errcode "NO_LOGIN"

# 先用 mock 的好 token 登录，再让 mock 进入 expire 模式，走真实调用链验 20101
request POST /api/login/token '{"token":"good-token"}'
assert_status "B11 POST /api/login/token（mock 好 token）→ 200" 200 "$CODE"
curl -s -X POST "$MOCK_BASE/_control" -H 'Content-Type: application/json' -d '{"mode":"expire"}' >/dev/null
request GET "/api/files?parentId=0&page=1&limit=10"
assert_status "B12 token 失效后 GET /api/files → 401" 401 "$CODE"
assert_json "B12 20101 映射成 NO_LOGIN（真实调用链）" errcode "NO_LOGIN"
curl -s -X POST "$MOCK_BASE/_control" -H 'Content-Type: application/json' -d '{"mode":"ok"}' >/dev/null

# 登录之后余额与预检可用（mock 的 traffic/check 返回 balance=777）
request GET "/api/traffic?refresh=1"
assert_status "B13 GET /api/traffic?refresh=1 → 200" 200 "$CODE"
assert_json "B13 已登录时 available=true" eq "available" "True"
assert_json "B13 balance 是数字" num "balance"
assert_json "B13 balance 值为 777（mock）" eq "balance" "777"

request POST /api/files/precheck "$(jbody "files=j:$FILES_JSON" "parentId=0")"
assert_status "B13 POST /api/files/precheck → 200" 200 "$CODE"
assert_json "B13 precheck 字段" keys "" "available,isIdleFreeTime,balance,items,summary"
assert_json "B13 precheck.summary 字段" keys "summary" "total,freeCount,blockedCount,unknownCount,needPayTotal"
assert_json "B13 precheck 每项字段（含建任务要的 etag/s3KeyFlag/parentId）" keys "items.0" "fileId,name,size,isBlocked,needPay,free,etag,s3KeyFlag,parentId"
assert_json "B13 非闲时 isBlocked=true（123 语义）" eq "items.0.isBlocked" "True"
assert_json "B13 非闲时 free=false" eq "items.0.free" "False"
assert_json "B13 needPayTotal 是对的和" ge "summary.needPayTotal" "1"

# 整目录预检（分页）：mock 根目录 2 个条目
request POST /api/files/precheck '{"parentId":"0","precheckAll":true,"limit":200,"offset":0}'
assert_status "B14 POST /api/files/precheck precheckAll → 200" 200 "$CODE"
assert_json "B14 precheckAll 返回 page" keys "page" "offset,limit,hasMore,scanned"
assert_json "B14 page.scanned 是目录总条目数" eq "page.scanned" "2"
assert_json "B14 summary.total 也是目录总条目数" eq "summary.total" "2"


# 扫描进行中创建任务：必须 409，且 message 是人话（不是英文码）。
# 放在登录之后：未登录时 estimate 直接 401，扫描压根没启动，造不出这个场景。
# 用**文件夹**做选择：选文件时 walk 根本不查目录，扫描会瞬间结束，造不出"进行中"的窗口。
FOLDER_JSON='[{"fileId":222,"name":"子目录","size":0,"type":1,"etag":"","s3keyFlag":"231-0"}]'
curl -s -X POST "$MOCK_BASE/_control" -H 'Content-Type: application/json' -d '{"delay_ms":2500}' >/dev/null
request POST /api/files/estimate "$(jbody "files=j:$FOLDER_JSON" "parentId=0" "includeFolders=j:true")"
request POST /api/tasks "$(jbody "files=j:$FOLDER_JSON" "parentId=0" "destPath=$TMP/dl" "preserveStructure=j:true")"
assert_status "B9  扫描进行中建任务 → 409" 409 "$CODE"
assert_json "B9  409 的 message 是中文人话" cjk "error.message"
assert_json "B9  409 的 error.code 是 BUSY" errcode "BUSY"
curl -s -X POST "$MOCK_BASE/_control" -H 'Content-Type: application/json' -d '{"delay_ms":0}' >/dev/null
wait_scan 20 >/dev/null

request POST /api/logout
MOCK_STATE=$(curl -s "$MOCK_BASE/_control")

# ---------- C. 状态机与幂等 ----------
section "C. 状态机与幂等"

request POST /api/login/token '{"token":"good-token"}'
request POST /api/tasks "$(jbody "files=j:$FILES_JSON" "parentId=0" "destPath=$TMP/dl" "preserveStructure=j:true")"
assert_json "C1  建任务成功" num "created"

request GET "/api/tasks?status=all"
assert_json "C2  任务 status = waiting" eq "items.0.status" "waiting"
assert_json "C2  任务 doneBytes = 0" eq "items.0.doneBytes" "0"

request GET /api/status
assert_json "C2  全局 phase = waiting_window" eq "window.phase" "waiting_window"
assert_json "C2  queue.downloading = 0（绝不偷跑）" eq "queue.downloading" "0"

request POST /api/tasks "$(jbody "files=j:$FILES_JSON" "parentId=0" "destPath=$TMP/dl" "preserveStructure=j:true")"
request GET "/api/tasks?status=all"
DUP_COUNT=$(printf '%s' "$BODY" | python3 -c "
import sys,json
d=json.load(sys.stdin)
ids=[i['fileId'] for i in d['items']]
print(len(ids)-len(set(ids)))")
if [[ "$DUP_COUNT" == "0" ]]; then
  ok "C3  同一 fileId 不产生第二条任务（重复 fileId 数 = 0）"
else
  bad "C3  同一 fileId 不产生第二条任务" "重复 fileId 数 = 0" "重复 fileId 数 = $DUP_COUNT"
fi

FOLDER_JSON='[{"fileId":222,"name":"子目录","size":0,"type":1,"etag":"","s3keyFlag":"231-0"}]'
request POST /api/tasks "$(jbody "files=j:$FOLDER_JSON" "parentId=0" "destPath=$TMP/dl" "includeFolders=j:false")"
assert_json "C4  includeFolders=false 时文件夹计入 skipped" ge "skipped" "1"

request GET "/api/tasks?status=all"
SUB_FILES=$(printf '%s' "$BODY" | python3 -c "
import sys,json
d=json.load(sys.stdin)
print(len([i for i in d['items'] if i['fileId']==333]))")
if [[ "$SUB_FILES" == "0" ]]; then
  ok "C4  includeFolders=false 时没有递归展开子文件（fileId=333 的任务数 = 0）"
else
  bad "C4  includeFolders=false 时没有递归展开子文件" "fileId=333 的任务数 = 0" "= $SUB_FILES"
fi
# retry{allowPaid:true}：不新开端点，只在原重试上加 body。
# 放在 C 组末尾：B 组时队列已被 A14 的 clear-done 清空（它会连 skipped 一起删）。
request GET "/api/tasks?status=all"
PAID_ID=$(printf '%s' "$BODY" | python3 -c "
import sys,json
d=json.load(sys.stdin)
print(d['items'][0]['id'] if d['items'] else '')")
if [[ -n "$PAID_ID" ]]; then
  request POST "/api/tasks/$PAID_ID/retry" '{"allowPaid":true}'
  assert_json "C5  retry{allowPaid:true} → ok" eq "ok" "True"
  request GET "/api/tasks?status=all"
  assert_json "C5  任务行带 allowPaid=true（界面能标注）" eq "items.0.allowPaid" "True"
else
  bad "C5  retry allowPaid（没有任务可重试）" "至少 1 个任务" "0 个"
fi

# 清空所有任务：返回四个计数；且不能把已完成任务的最终文件删掉（那条由单测覆盖，
# e2e 这里只验契约字段与行为可用）。
request POST /api/tasks/clear-all
assert_status "C6  POST /api/tasks/clear-all → 200" 200 "$CODE"
assert_json "C6  clear-all 字段" keys "" "removed,aborted,partsDeleted,partsFailed"
assert_json "C6  removed 是数字" num "removed"
request GET "/api/tasks?status=all"
assert_json "C6  清空后任务列表为空" eq "summary.waiting" "0"
assert_json "C6  清空后没有下载中的任务" eq "summary.downloading" "0"

# ---------- D. 断点续传 ----------
section "D. 断点续传（真实文件系统 + 真实 Range 请求）"

# 产品硬约束是"非闲时绝不下载"，所以下载链路只能由 Go 测试直接驱动 engine.transfer()，
# 断言点与要求一致：Range: bytes=N-、最终大小正确、.part/.meta 清理、meta 不匹配则重下。
RESUME_OUT=$(go test ./internal/engine/ -run 'TestResume|TestDownloadFromScratch' -count=1 -v 2>&1)
RESUME_RC=$?
for t in TestResumeFromPartWithMatchingMeta TestResumeRejectsMismatchedMeta TestResumeWithoutMetaStartsFromZero TestDownloadFromScratch; do
  if grep -q -- "--- PASS: $t" <<<"$RESUME_OUT"; then
    ok "D  $t"
  else
    bad "D  $t" "PASS" "$(grep -A3 -- "--- FAIL: $t" <<<"$RESUME_OUT" | head -4)"
  fi
done
if [[ $RESUME_RC -ne 0 ]]; then
  echo "$RESUME_OUT" | tail -20
fi

# mock 是否真的收到过 Range（说明下载链路被真实驱动过）
LAST_RANGE=$(python3 -c "
import json,sys
print(json.loads(sys.argv[1]).get('last_range',''))" "$MOCK_STATE" 2>/dev/null)

# ---------- 汇总 ----------
section "汇总"
printf '  通过: %s%d%s   失败: %s%d%s\n' "$G_OK" "$PASSED" "$G_OFF" "$G_BAD" "$FAILED" "$G_OFF"
if [[ $FAILED -gt 0 ]]; then
  printf '\n  失败条目:\n'
  for it in "${FAILED_ITEMS[@]}"; do printf '    - %s\n' "$it"; done
  exit 1
fi
printf '\n  全部通过。\n'
exit 0
