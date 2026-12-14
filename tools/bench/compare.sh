#!/usr/bin/env bash
# Compare two dagda benchmark JSON files produced by tools/bench/run.sh.
set -euo pipefail

THRESHOLD="5"
FAIL_ON_REGRESSION="false"
POSITIONAL=()

usage() {
  cat >&2 <<'EOF'
Usage: tools/bench/compare.sh <baseline.json> <candidate.json> [options]

Compares scenarios and metrics between two benchmark JSON files.
Lower is better for latency, CPU time, memory, bytes, and allocations;
higher is better for throughput (*_per_sec, *_ops_sec, *_rps).

When either run recorded host load1 > cores, prints a host-load warning and
auto-gates latency comparisons on min_ms (plus load-independent metrics like
cpu_ms, allocs_per_op, bytes_per_op, max_rss_kb, and binary size).

Options:
  --threshold <pct>           Regression/improvement threshold % (default: 5)
  --fail-on-regression [pct]  Exit 1 if any gated metric regresses beyond threshold
                              (optional <pct> overrides --threshold for compatibility)
  -h, --help                  Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --threshold)
      THRESHOLD="$2"
      shift 2
      ;;
    --fail-on-regression)
      FAIL_ON_REGRESSION="true"
      if [[ $# -ge 2 && "$2" =~ ^[0-9]+([.][0-9]+)?$ ]]; then
        THRESHOLD="$2"
        shift 2
      else
        shift
      fi
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    -*)
      echo "Unknown option: $1" >&2
      usage
      exit 2
      ;;
    *)
      POSITIONAL+=("$1")
      shift
      ;;
  esac
done

if [[ ${#POSITIONAL[@]} -ne 2 ]]; then
  usage
  exit 2
fi

BASE_FILE="${POSITIONAL[0]}"
CAND_FILE="${POSITIONAL[1]}"

python3 - "${BASE_FILE}" "${CAND_FILE}" "${THRESHOLD}" "${FAIL_ON_REGRESSION}" <<'PY'
import json
import signal
import sys

if hasattr(signal, "SIGPIPE"):
    signal.signal(signal.SIGPIPE, signal.SIG_DFL)

base_path, cand_path, threshold_str, fail_str = sys.argv[1:5]
threshold = float(threshold_str)
fail_on_regression = fail_str == "true"

with open(base_path, "r", encoding="utf-8") as f:
    base = json.load(f)
with open(cand_path, "r", encoding="utf-8") as f:
    cand = json.load(f)


def fmt_meta(label, d):
    parts = [f"{d.get('commit', '?')}"]
    if d.get("branch"):
        parts.append(f"branch={d['branch']}")
    if d.get("dirty") is True:
        parts.append("dirty")
    tag = d.get("variant") or d.get("tag")
    if tag:
        parts.append(f"variant={tag}")
    parts.append(f"({d.get('timestamp', '?')})")
    line = f"{label}: " + " ".join(parts)
    host = d.get("host")
    if isinstance(host, dict):
        cores = host.get("cores", "?")
        l0 = host.get("load1_start", "?")
        l1 = host.get("load1_end", "?")
        rt = host.get("runtime", "")
        line += f"  [cores={cores}, load1={l0}->{l1}" + (f", {rt}]" if rt else "]")
    return line


def host_loaded(d):
    host = d.get("host")
    if not isinstance(host, dict):
        return False, None
    cores = host.get("cores") or 0
    l0 = host.get("load1_start")
    l1 = host.get("load1_end")
    loads = [v for v in (l0, l1) if isinstance(v, (int, float))]
    if cores > 0 and loads and max(loads) > cores:
        return True, (cores, l0, l1)
    return False, None


print(fmt_meta("Baseline ", base))
print(fmt_meta("Candidate", cand))

b_loaded, b_info = host_loaded(base)
c_loaded, c_info = host_loaded(cand)
any_loaded = b_loaded or c_loaded
if any_loaded:
    details = []
    if b_loaded:
        details.append(f"baseline load1={b_info[1]}->{b_info[2]} > {b_info[0]} cores")
    if c_loaded:
        details.append(f"candidate load1={c_info[1]}->{c_info[2]} > {c_info[0]} cores")
    print(
        f"\nWARNING: Host was loaded during benchmark ({'; '.join(details)}).\n"
        f"         Wall-clock percentiles (p50/p95/max/mean) may be noisy; "
        f"auto-gating latency regressions on min_ms and load-independent metrics.",
        file=sys.stderr,
    )
print()


def normalize_metrics(metrics):
    out = dict(metrics)
    # Compat with legacy runs that emitted median_ms instead of p50_ms.
    if "median_ms" in out and "p50_ms" not in out:
        out["p50_ms"] = out.pop("median_ms")
    return out


def higher_is_better(metric):
    return metric.endswith(("_per_sec", "_ops_sec", "_rps", "_throughput"))


def is_meta_metric(metric):
    return metric in ("n",)


def is_noisy_under_load(metric, scenario_metrics):
    # When the host is loaded, wall-clock percentiles and throughput derived
    # from p50_ms are noisy; gate on min_ms (when present) and load-independent
    # metrics (cpu_ms, allocs_per_op, bytes_per_op, max_rss_kb, *_bytes).
    if metric in ("p50_ms", "p95_ms", "max_ms", "mean_ms", "turns_per_sec"):
        return "min_ms" in scenario_metrics
    if metric == "ns_per_op":
        return True
    return False


base_sc = base.get("scenarios", {})
cand_sc = cand.get("scenarios", {})
all_scenarios = sorted(set(base_sc.keys()) | set(cand_sc.keys()))

rows = []
regressions = []

for sc in all_scenarios:
    bm = normalize_metrics(base_sc.get(sc, {}))
    cm = normalize_metrics(cand_sc.get(sc, {}))
    for metric in sorted(set(bm.keys()) | set(cm.keys())):
        bv = bm.get(metric)
        cv = cm.get(metric)
        if bv is None or cv is None:
            rows.append((sc, metric, str(bv), str(cv), "n/a", "missing"))
            continue
        if is_meta_metric(metric):
            rows.append((sc, metric, f"{bv:g}", f"{cv:g}", "-", "info"))
            continue
        delta = cv - bv
        pct = (delta / bv * 100.0) if bv != 0 else (0.0 if cv == 0 else float("inf"))
        hib = higher_is_better(metric)
        regr_pct = (-pct) if hib else pct
        impr_pct = pct if hib else (-pct)
        noisy = any_loaded and is_noisy_under_load(metric, cm)

        if regr_pct > threshold:
            status = "REGR(loaded)" if noisy else "REGR"
            if not noisy:
                regressions.append((sc, metric, bv, cv, pct))
        elif impr_pct > threshold:
            status = "IMPR(loaded)" if noisy else "IMPR"
        else:
            status = "same"

        pct_str = f"{pct:+.2f}%" if pct != float("inf") else "+inf%"
        rows.append((sc, metric, f"{bv:g}", f"{cv:g}", pct_str, status))

headers = ("Scenario", "Metric", "Baseline", "Candidate", "Delta", "Status")
widths = [len(h) for h in headers]
for r in rows:
    for i, col in enumerate(r):
        widths[i] = max(widths[i], len(col))

fmt = f"{{:<{widths[0]}}}  {{:<{widths[1]}}}  {{:>{widths[2]}}}  {{:>{widths[3]}}}  {{:>{widths[4]}}}  {{:<{widths[5]}}}"
print(fmt.format(*headers))
print("  ".join("-" * w for w in widths))
for r in rows:
    print(fmt.format(*r))

if fail_on_regression and regressions:
    print(f"\nFAIL: {len(regressions)} gated metric(s) regressed beyond {threshold:g}% threshold:", file=sys.stderr)
    for sc, metric, bv, cv, pct in regressions:
        print(f"  - {sc}.{metric}: {bv:g} -> {cv:g} ({pct:+.2f}%)", file=sys.stderr)
    sys.exit(1)
PY
