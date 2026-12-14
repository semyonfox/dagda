#!/usr/bin/env bash
# Unified dev-only benchmark harness for dagda.
# Builds static binaries into a temp dir, runs synthetic-fixture CLI & Go
# microbenchmarks, and emits standard JSON. Runs fully offline: the CLI gets
# DAGDA_OFFLINE=1 and the pricing refresh is benchmarked against a local
# httptest server, so results never depend on GitHub or the network.
#
# Output schema:
#   {
#     "commit": "...", "branch": "...", "dirty": false, "variant": "...",
#     "timestamp": "...",
#     "host": {"cores": N, "load1_start": X, "load1_end": Y, "kernel": "...", "runtime": "..."},
#     "scenarios": {"name": {"metric": value}}
#   }
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

OUTPUT_FILE=""
TAG=""
RUNS=15
COLD_RUNS=7
BENCHTIME="500ms"
SESSIONS=20
TURNS_PER_SESSION=250

usage() {
  cat >&2 <<'EOF'
Usage: tools/bench/run.sh [options]

Options:
  -o, --output <file>       Write JSON output to file (default: stdout)
  --tag, --variant <label>  Optional label/variant recorded in JSON metadata
  --runs <N>                Measured iterations for warm/fast CLI runs (default: 15)
  --cold-runs <N>           Measured iterations for cold ingest runs (default: 7)
  --benchtime <dur>         Go benchmark duration per benchmark (default: 500ms)
  --sessions <N>            Synthetic JSONL session files (default: 20)
  --turns-per-session <N>   Synthetic turns per session file (default: 250)
  -h, --help                Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    -o|--output)
      OUTPUT_FILE="$2"
      shift 2
      ;;
    --tag|--variant)
      TAG="$2"
      shift 2
      ;;
    --runs)
      RUNS="$2"
      shift 2
      ;;
    --cold-runs)
      COLD_RUNS="$2"
      shift 2
      ;;
    --benchtime)
      BENCHTIME="$2"
      shift 2
      ;;
    --sessions)
      SESSIONS="$2"
      shift 2
      ;;
    --turns-per-session)
      TURNS_PER_SESSION="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      usage
      exit 2
      ;;
  esac
done

LOAD1_START="$(python3 -c 'import os; print(f"{os.getloadavg()[0]:.2f}")' 2>/dev/null || echo "0.00")"

TMP_ROOT="$(mktemp -d -t dagda-bench-XXXXXX)"
trap 'rm -rf "${TMP_ROOT}"' EXIT

BIN_DIR="${TMP_ROOT}/bin"
mkdir -p "${BIN_DIR}"

echo "[bench] building static binaries (CGO_ENABLED=0 -trimpath)..." >&2
(
  cd "${REPO_ROOT}/engine"
  CGO_ENABLED=0 go build -trimpath -o "${BIN_DIR}/" ./cmd/dagda ./cmd/dagda-statusline
)

echo "[bench] running Go microbenchmarks (-benchtime=${BENCHTIME})..." >&2
GO_BENCH_OUT="${TMP_ROOT}/go_bench.txt"
(
  cd "${REPO_ROOT}/engine"
  go test -bench=. -benchmem -benchtime="${BENCHTIME}" -run='^$' \
    ./internal/ingest ./internal/pricing ./internal/statusline > "${GO_BENCH_OUT}"
)

COMMIT="$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || echo "unknown")"
BRANCH="$(git -C "${REPO_ROOT}" rev-parse --abbrev-ref HEAD 2>/dev/null || echo "unknown")"
DIRTY="false"
if [[ -n "$(git -C "${REPO_ROOT}" status --porcelain 2>/dev/null || true)" ]]; then
  DIRTY="true"
fi
RUNTIME="$(go version 2>/dev/null | sed 's/^go version //' || echo "unknown")"
TIMESTAMP="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"

echo "[bench] running CLI & synthetic-fixture benchmarks..." >&2
JSON_OUT="$(python3 - \
  "${BIN_DIR}" "${TMP_ROOT}" "${GO_BENCH_OUT}" \
  "${COMMIT}" "${BRANCH}" "${DIRTY}" "${TAG}" "${TIMESTAMP}" "${LOAD1_START}" "${RUNTIME}" \
  "${RUNS}" "${COLD_RUNS}" "${SESSIONS}" "${TURNS_PER_SESSION}" <<'PY'
import json
import os
import platform
import re
import resource
import shutil
import statistics
import subprocess
import sys
import time

bin_dir = sys.argv[1]
tmp_root = sys.argv[2]
go_bench_path = sys.argv[3]
commit = sys.argv[4]
branch = sys.argv[5]
dirty = sys.argv[6] == "true"
variant = sys.argv[7]
timestamp = sys.argv[8]
load1_start = round(float(sys.argv[9]), 2)
runtime_str = sys.argv[10]
runs = int(sys.argv[11])
cold_runs = int(sys.argv[12])
sessions = int(sys.argv[13])
turns_per_session = int(sys.argv[14])

dagda_bin = os.path.join(bin_dir, "dagda")
statusline_bin = os.path.join(bin_dir, "dagda-statusline")

# Detect GNU /usr/bin/time for per-process Max RSS (KB)
gnu_time = "/usr/bin/time" if os.path.exists("/usr/bin/time") else None


def percentile(values, pct):
    if not values:
        return 0.0
    s = sorted(values)
    k = (len(s) - 1) * (pct / 100.0)
    f = int(k)
    c = min(f + 1, len(s) - 1)
    if f == c:
        return float(s[f])
    return float(s[f] + (s[c] - s[f]) * (k - f))


def round_metric(v, digits=3):
    return round(float(v), digits)


def children_cpu_sec():
    ru = resource.getrusage(resource.RUSAGE_CHILDREN)
    return ru.ru_utime + ru.ru_stime


def measure_cmd(cmd, env, stdin_bytes=None, iterations=10, warmup=2, pre_hook=None):
    for _ in range(warmup):
        if pre_hook:
            pre_hook()
        p = subprocess.run(cmd, input=stdin_bytes, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        if p.returncode != 0:
            raise RuntimeError(f"command failed ({p.returncode}): {' '.join(cmd)}\n{p.stderr.decode('utf-8', 'replace')}")

    latencies_ms = []
    cpu_samples_ms = []
    for _ in range(iterations):
        if pre_hook:
            pre_hook()
        c0 = children_cpu_sec()
        t0 = time.perf_counter_ns()
        p = subprocess.run(cmd, input=stdin_bytes, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        t1 = time.perf_counter_ns()
        c1 = children_cpu_sec()
        if p.returncode != 0:
            raise RuntimeError(f"command failed ({p.returncode}): {' '.join(cmd)}\n{p.stderr.decode('utf-8', 'replace')}")
        latencies_ms.append((t1 - t0) / 1e6)
        cpu_samples_ms.append(max(0.0, (c1 - c0) * 1000.0))

    max_rss_kb = None
    if gnu_time:
        if pre_hook:
            pre_hook()
        rss_file = os.path.join(tmp_root, "rss.txt")
        p = subprocess.run(
            [gnu_time, "-f", "%M", "-o", rss_file] + cmd,
            input=stdin_bytes,
            env=env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE,
        )
        if p.returncode == 0 and os.path.exists(rss_file):
            raw = open(rss_file, "r", encoding="utf-8").read().strip()
            if raw.isdigit():
                max_rss_kb = int(raw)

    res = {
        "min_ms": round_metric(min(latencies_ms)),
        "p50_ms": round_metric(statistics.median(latencies_ms)),
        "p95_ms": round_metric(percentile(latencies_ms, 95)),
        "max_ms": round_metric(max(latencies_ms)),
        "mean_ms": round_metric(statistics.fmean(latencies_ms)),
        "cpu_ms": round_metric(statistics.median(cpu_samples_ms)),
        "n": len(latencies_ms),
    }
    if max_rss_kb is not None:
        res["max_rss_kb"] = max_rss_kb
    return res


# 1. Build isolated synthetic fixture environment
home_dir = os.path.join(tmp_root, "home")
claude_dir = os.path.join(tmp_root, "claude")
cache_dir = os.path.join(tmp_root, "cache")
config_dir = os.path.join(tmp_root, "config")
proj_dir = os.path.join(claude_dir, "projects", "bench-project")
os.makedirs(home_dir, exist_ok=True)
os.makedirs(proj_dir, exist_ok=True)
os.makedirs(cache_dir, exist_ok=True)
os.makedirs(config_dir, exist_ok=True)

total_turns = sessions * turns_per_session
models = ["claude-sonnet-4-6", "claude-opus-4-6", "claude-haiku-4-5"]
for s in range(sessions):
    day = 1 + (s % 28)
    session_id = f"bench-sess-{s:03d}"
    path = os.path.join(proj_dir, f"{session_id}.jsonl")
    lines = []
    for t in range(turns_per_session):
        hour = (t // 60) % 24
        minute = t % 60
        model = models[(s + t) % len(models)]
        rec = {
            "type": "assistant",
            "timestamp": f"2026-09-{day:02d}T{hour:02d}:{minute:02d}:00Z",
            "requestId": f"req-{s:03d}-{t:04d}",
            "sessionId": session_id,
            "message": {
                "id": f"msg-{s:03d}-{t:04d}",
                "model": model,
                "usage": {
                    "input_tokens": 1200 + (t % 500),
                    "output_tokens": 350 + (t % 200),
                    "cache_read_input_tokens": 8000 + (t % 1000),
                    "cache_creation_input_tokens": 400 if (t % 10 == 0) else 0,
                },
            },
        }
        lines.append(json.dumps(rec, separators=(",", ":")))
    with open(path, "w", encoding="utf-8") as f:
        f.write("\n".join(lines) + "\n")

# Codex rollouts: one shell call per turn with a large output the parser skips,
# and a cumulative token_count, the shape codex writes
codex_home = os.path.join(tmp_root, "codex")
codex_sessions = os.path.join(codex_home, "sessions", "2026", "09")
os.makedirs(codex_sessions, exist_ok=True)
tool_output = "x" * 2048
for s in range(sessions):
    day = 1 + (s % 28)
    sid = f"bench-codex-{s:03d}"
    lines = [
        json.dumps({"timestamp": f"2026-09-{day:02d}T00:00:00Z", "type": "session_meta",
                    "payload": {"id": sid, "cwd": "/proj", "model_provider": "openai", "thread_source": "cli", "model": "gpt-5"}}),
        json.dumps({"timestamp": f"2026-09-{day:02d}T00:00:01Z", "type": "turn_context",
                    "payload": {"model": "gpt-5", "cwd": "/proj"}}),
    ]
    total = {"input_tokens": 0, "cached_input_tokens": 0, "cache_write_input_tokens": 0, "output_tokens": 0, "reasoning_output_tokens": 0}
    for t in range(turns_per_session):
        ts = f"2026-09-{day:02d}T{(t // 60) % 24:02d}:{t % 60:02d}:02Z"
        last = {"input_tokens": 1200 + (t % 500), "cached_input_tokens": 1000, "cache_write_input_tokens": 0,
                "output_tokens": 350 + (t % 200), "reasoning_output_tokens": 0}
        for k in total:
            total[k] += last[k]
        lines.append(json.dumps({"timestamp": ts, "type": "response_item", "payload": {
            "type": "function_call", "name": "shell", "arguments": json.dumps({"command": ["bash", "-lc", "cd /proj/sub && make"]})}}))
        lines.append(json.dumps({"timestamp": ts, "type": "response_item", "payload": {
            "type": "function_call_output", "output": tool_output}}))
        lines.append(json.dumps({"timestamp": ts, "type": "event_msg", "payload": {
            "type": "token_count", "info": {"total_token_usage": dict(total), "last_token_usage": last}}}))
    with open(os.path.join(codex_sessions, f"rollout-2026-09-{day:02d}T00-00-00-{sid}.jsonl"), "w", encoding="utf-8") as f:
        f.write("\n".join(lines) + "\n")

base_env = {
    "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
    "HOME": home_dir,
    "XDG_CACHE_HOME": cache_dir,
    "XDG_CONFIG_HOME": config_dir,
    "CLAUDE_CONFIG_DIR": claude_dir,
    "CLAUDE_CONFIG_DIRS": "",
    "CODEX_HOME": codex_home,
    "DAGDA_OFFLINE": "1",
    "DAGDA_PRICING_FILE": os.path.join(tmp_root, "missing-pricing.json"),
    "DAGDA_PLANS_FILE": os.path.join(tmp_root, "missing-plans.json"),
    "COLUMNS": "100",
    "NO_COLOR": "1",
    "TZ": "UTC",
}

scenarios = {}

# 2. Binary / bundle sizes
scenarios["binary_size"] = {
    "dagda_bytes": os.path.getsize(dagda_bin),
    "dagda_statusline_bytes": os.path.getsize(statusline_bin),
}

# 3. CLI startup latency (`dagda version`)
scenarios["cli_startup_version"] = measure_cmd(
    [dagda_bin, "version"],
    env=base_env,
    iterations=runs,
    warmup=3,
)

# 4. Statusline steady-state CLI latency (`dagda-statusline`)
statusline_payload = json.dumps({
    "rate_limits": {
        "five_hour": {"used_percentage": 42.5, "resets_at": 1797182400},
        "seven_day": {"used_percentage": 18.0, "resets_at": 1797614400},
    }
}).encode("utf-8")
scenarios["cli_statusline_steady"] = measure_cmd(
    [statusline_bin],
    env=base_env,
    stdin_bytes=statusline_payload,
    iterations=runs,
    warmup=3,
)

# summary defaults to the last 30 days and the fixture is dated 2026-09, so
# every summary scenario passes -a or it would price nothing
# 5. Cold ingest + summary (`dagda summary -a --agent claude --json`)
def clear_cache():
    if os.path.exists(cache_dir):
        shutil.rmtree(cache_dir)
    os.makedirs(cache_dir, exist_ok=True)

cold_res = measure_cmd(
    [dagda_bin, "summary", "-a", "--agent", "claude", "--json"],
    env=base_env,
    iterations=cold_runs,
    warmup=1,
    pre_hook=clear_cache,
)
if cold_res["p50_ms"] > 0:
    cold_res["turns_per_sec"] = round_metric(total_turns / (cold_res["p50_ms"] / 1000.0), 1)
scenarios["cli_summary_cold"] = cold_res

# 6. Warm cached summary (`dagda summary -a --agent claude --json`)
# Cache is already populated by the last cold run above.
warm_res = measure_cmd(
    [dagda_bin, "summary", "-a", "--agent", "claude", "--json"],
    env=base_env,
    iterations=runs,
    warmup=2,
)
if warm_res["p50_ms"] > 0:
    warm_res["turns_per_sec"] = round_metric(total_turns / (warm_res["p50_ms"] / 1000.0), 1)
scenarios["cli_summary_warm"] = warm_res

# 7. Warm cached daily report (`dagda daily --agent claude --json`)
scenarios["cli_daily_warm"] = measure_cmd(
    [dagda_bin, "daily", "--agent", "claude", "--json"],
    env=base_env,
    iterations=runs,
    warmup=2,
)

# 8. Model price lookup (`dagda price`): pricing load plus one Find
scenarios["cli_price_lookup"] = measure_cmd(
    [dagda_bin, "price", "claude-opus-4-6"],
    env=base_env,
    iterations=runs,
    warmup=2,
)

# 9. Codex provider, cold then warm (`dagda summary -a --agent codex --json`)
codex_cold = measure_cmd(
    [dagda_bin, "summary", "-a", "--agent", "codex", "--json"],
    env=base_env,
    iterations=cold_runs,
    warmup=1,
    pre_hook=clear_cache,
)
if codex_cold["p50_ms"] > 0:
    codex_cold["turns_per_sec"] = round_metric(total_turns / (codex_cold["p50_ms"] / 1000.0), 1)
scenarios["cli_codex_summary_cold"] = codex_cold
codex_warm = measure_cmd(
    [dagda_bin, "summary", "-a", "--agent", "codex", "--json"],
    env=base_env,
    iterations=runs,
    warmup=2,
)
if codex_warm["p50_ms"] > 0:
    codex_warm["turns_per_sec"] = round_metric(total_turns / (codex_warm["p50_ms"] / 1000.0), 1)
scenarios["cli_codex_summary_warm"] = codex_warm

# 10. Parse Go microbenchmarks
bench_map = {
    "BenchmarkClaudeScanFile": "go_bench_claude_scan_file",
    "BenchmarkRunCachedWarm": "go_bench_cache_warm",
    "BenchmarkStatusline": "go_bench_statusline",
    "BenchmarkCodexScanFile": "go_bench_codex_scan_file",
    "BenchmarkLoadBundled": "go_bench_pricing_load_bundled",
    "BenchmarkLoadCachedCopy": "go_bench_pricing_load_cached_copy",
    "BenchmarkLookup": "go_bench_pricing_lookup",
    "BenchmarkRefreshNotModified": "go_bench_pricing_refresh_304",
    "BenchmarkRefreshDownload": "go_bench_pricing_refresh_download",
}
bench_re = re.compile(
    r"^(Benchmark\w+)(?:-\d+)?\s+\d+\s+([\d.]+)\s+ns/op\s+([\d.]+)\s+B/op\s+([\d.]+)\s+allocs/op"
)
with open(go_bench_path, "r", encoding="utf-8") as f:
    for line in f:
        m = bench_re.match(line.strip())
        if not m:
            continue
        bname = m.group(1)
        scenario_key = bench_map.get(bname, "go_bench_" + bname.lower())
        scenarios[scenario_key] = {
            "ns_per_op": round_metric(float(m.group(2)), 1),
            "bytes_per_op": round_metric(float(m.group(3)), 1),
            "allocs_per_op": round_metric(float(m.group(4)), 1),
        }

try:
    load1_end = round(os.getloadavg()[0], 2)
except OSError:
    load1_end = 0.0

payload = {
    "commit": commit,
    "branch": branch,
    "dirty": dirty,
    "variant": variant,
    "timestamp": timestamp,
    "host": {
        "cores": os.cpu_count() or 0,
        "load1_start": load1_start,
        "load1_end": load1_end,
        "kernel": f"{platform.system()} {platform.release()}",
        "runtime": runtime_str,
    },
    "scenarios": scenarios,
}
print(json.dumps(payload, indent=2))
PY
)"

if [[ -n "${OUTPUT_FILE}" ]]; then
  mkdir -p "$(dirname "${OUTPUT_FILE}")"
  printf '%s\n' "${JSON_OUT}" > "${OUTPUT_FILE}"
  echo "[bench] wrote results to ${OUTPUT_FILE}" >&2
else
  printf '%s\n' "${JSON_OUT}"
fi
