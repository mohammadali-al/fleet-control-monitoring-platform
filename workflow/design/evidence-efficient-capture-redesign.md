# Evidence Capture Redesign — Efficiency (WORKING NOTES, paused)

**Status:** requirements gathered + direction chosen; **paused** to handle urgent work. Resume from "Where we are / Next".
**Date opened:** 2026-12-06
**Owner:** operator (bierellow) + supervisor (Claude)
**Related:** `binary-evidence-storage.md`, `evidence-timeline-and-prune.md`. This redesign likely **supersedes/reshapes** T-0109 (optional-evidence-capture-profiles) and changes the whole capture approach.

> There is also a parallel chat with an external AI (the operator holds it) that proposed the technical architecture. The follow-up prompt sent to it is at the bottom of this file; its next answer is still pending.

---

## 1. Why we're doing this

Current capture is effectively a **full packet log in JSON** of *everything on the box*, always-on. It's far denser than the operator needs.

Measured from real data (`/home/bierellow/Research/Architecture/workers/Dec 5/m3/x/airesi01-9`):
- **9.0 GB** for ONE worker in **~4 hours** (Dec 2 18:49–23:00).
- 200 NDJSON segment files (~51 MB each, rolls at 50 MB) + 34 json.
- Extrapolated need: **~6 workers × ~10 days each** → enormous storage.

Each record = one packet, carrying `session_id`, nanosecond `timestamp`, `protocol`, `src`, `dst`, `flags`, `payload_status`, `payload_bytes_full`, **full `payload_sha256` (64 hex)**, **base64 `payload_head`**, `src_ip_used` → ~1060 bytes/packet. The payload + hash are the bulk of the weight.

Operator's own framing: capture is "too dense", "too much inefficient", and likely **over-designed because the need wasn't conveyed well**. Goal: go back to zero, gather the real need, redesign for efficiency.

---

## 2. What the data actually is (measured, whole folder)

| Protocol | Records |
|---|---|
| TCP | 16,064,831 |
| UDP | 865,795 (ALL port 53 = DNS) |
| ICMP | 152 (just error replies to failed conns) |

- Workload = a **flood of tiny TCP connections** (mostly 1–3 packets each, unique ephemeral src port) to essentially **one** destination (`185.185.240.132:443`), plus DNS lookups.
- **No QUIC/HTTP3** (zero UDP/443). **No meaningful raw/packet sockets** (152 ICMP out of ~17M). **No docker.** Kernels ≥ 5.15 (confirmed OK).
- Loopback/DNS is a *small* fraction — the bulk is legit command-generated connections, NOT noise. So the win is **representation** (flow/aggregate, not per-packet payloads), not filtering.

---

## 3. Requirements gathered (confirmed by operator)

**Purpose:** "Proof of what a command did" — **plus an outcome overview**: how many connections/requests the command made, how many responded, how many dropped/timed-out, and roughly how much data. Example phrasing: "40% of connections dropped (could be the remote server, or local-network / packet never got out)." → This is **flow/connection-outcome** data, NOT packet payloads.

**Detail level:** operator unsure → recommendation accepted implicitly: **per-connection rows + a rolled-up summary**, NO payloads. (See granularity note below.)

**Granularity:** OK with "per-connection rows + summary". Key operator question — *how much does this actually save?* Answer (from their real data):
- Per-connection rows (no payload/hash, compact): **~5–10×** smaller — limited here *because* connections are ~1–3 packets each (flows ≈ packets in count), each row ~150 B vs ~1060 B.
- **Rolled-up by (destination, outcome)** in time buckets: **~100–1000×+** (50k near-identical connections → a few rows).
- Recommendation: per-connection rows **but deduplicated/rolled-up by (destination, outcome)** so you keep "show me the failures to X" drill-down without storing 50k redundant rows. Pure one-row-per-connection only buys ~10×.

**Destination identity:** **Names/domains too** (hostname via DNS lookup or TLS SNI), not just IP:port. Their DNS is normal UDP/53 (visible), so DNS-based names will work; SNI as backup.

**Drop attribution (local vs remote):** **Approximate is fine** for now (refused / timed-out / reset / failed-locally, best-effort). → **Remember for later:** operator explicitly wants to revisit the *exact* "never left the box / local-network vs remote-didn't-answer" distinction in a future discussion (days/months out). Don't lose this.

**When to capture:**
- **Only during a command/session.**
- **UI toggle per relevant section** to turn logging on/off. **Default OFF.**
- When about to run with logging OFF, **warn the operator and require explicit OK** to continue.
- **Reliability requirement (critical):** when a command runs, under ANY circumstances, if it made any request/connection it MUST be captured. If terminated by the operator, capture stops and no more packets are sent.

**On terminate:** **Kill the whole process tree + stop capture** (strongest "terminated = nothing more sent"). Handles background/daemonised children.

**Terminate-timing concern (operator raised):** the Terminate click at t=10 may reach each worker later / at different times due to unstable network. Question: capture until terminate actually lands per worker, or trim the log to the click timestamp?
- **Supervisor recommendation (accepted direction): DO NOT trim. Each worker is the source of truth.** Capture until the kill actually completes on that worker. Record **two timestamps**: `terminate_requested_at` (operator click) and `capture_stopped_at` (per-worker actual stop). Rationale: packets between click and kill are real connections the command made (must keep per the reliability rule); trimming discards valid evidence and depends on fragile panel↔worker clock sync; not trimming is simpler and the timestamp delta is itself useful (command-control latency). "Nothing more sent" is guaranteed by kill-tree+stop on the worker, not by trimming.

---

## 4. Proposed architecture (from external AI) — plain summary

**Idea: put each command in its own sealed box, attach tiny in-kernel meters to that box, give the box a kill switch.**

- **cgroup v2** per run (`/sys/fs/cgroup/<agent>/runs/<run_id>`): command started *inside* it via `clone3(CLONE_INTO_CGROUP)` (Go `SysProcAttr{UseCgroupFD, CgroupFD}`); every descendant inherits it, can't escape.
- **eBPF programs attached to that cgroup only** (zero cost when off, near-zero for other processes). Needs kernel ≥ 5.15 (CLONE_INTO_CGROUP, cgroup.kill, socket-local storage, ring buffer):
  - `cgroup/connect4/connect6` + `sendmsg4/6`: every connection attempt (incl. unconnected UDP); can refuse new conns during shutdown.
  - `sock_ops` (state-change cb): SYN sent, established, state changes, RTO; final counters (segs_in/out, bytes_acked/received, total_retrans) read at CLOSE.
  - `cgroup_skb` egress/ingress: packet/byte counts; copy first bytes for hostname extraction; drop packets during shutdown.
  - one tracepoint `syscalls:sys_exit_connect` (filtered by cgroup id first): catches synchronous local errors (EADDRNOTAVAIL, ENETUNREACH, EPERM). Only host-wide hook, ~ns cost.
- **In-flight state in `BPF_MAP_TYPE_SK_STORAGE`** (freed with the socket → no table to leak even at 50k conns/s).
- **Outcome classification:** failed-locally (connect() err ≠ EINPROGRESS, or egress never saw a packet), refused (SYN_SENT→CLOSE, segs_in≥1 = RST), timed-out (SYN_SENT→CLOSE, segs_in==0, or ICMP unreachable), established (then normal FIN vs reset), killed (closed after shutdown began — kept separate so our teardown isn't counted as resets), UDP replied/no-reply.
- **Hostnames (best-effort, record `name_source`):** TLS SNI (copy ~2 KB of first payload starting 0x16 0x03, parse in userspace; dedupe per (daddr,dport)); DNS (copy src-port-53 packets, build IP→name map); fallback HTTP Host; else none.
- **Kernel-side aggregation:** key `(proto, daddr, dport, outcome)`; values count/packets/bytes-each-way/first_seen/last_seen/log2 duration histogram; keep full detail rows only for first N (≈3) per key; userspace drains map every 1–2 s (batch lookup-and-delete) → **storage grows with distinct destinations × time, not connection count.** Overflow → coarser `(daddr, outcome)` + distinct-port count → global counter, mark truncated.
- **Shutdown sequence:** set fence flag (connect hooks return EPERM, egress drops all) → write `cgroup.kill` → wait `cgroup.events` populated=0, ~2 s → final drain, mark still-open as killed, detach, remove cgroup. Same on normal exit.
- **Overhead:** ~1–2% of one core at ~150k pps; nothing loaded when off.
- Known blind spots (raw/L2 sockets, work handed to daemons, QUIC/ECH, systemd-resolved varlink DNS) → **all confirmed not applicable to this operator's workload**, so the **plain cgroup+eBPF path (no per-run netns) is sufficient.**
- Build options: libbpf CO-RE, or cilium/ebpf (Go), or Aya (Rust). Prototype: bpftrace, Inspektor Gadget. (Tetragon = too heavy for one off-by-default feature.)

---

## 5. Supervisor assessment (not a rubber-stamp)

- **Well-matched, NOT over-engineered** — crucially because the *simpler* options (periodic `ss` sampling, conntrack/netlink) were shown to genuinely **break on this exact workload** (miss ms-long connections; drop events / fill conntrack at 50k conns/s). The sophistication buys correctness actually needed.
- **Caveats to keep in mind:** (a) it's a real build + maintenance burden (kernel portability via CO-RE, careful testing); (b) prereqs: kernel ≥5.15 (OK) + root on agent (agent already runs as root); (c) blind spots — N/A here but document "attribution covers this process tree only".
- Reaches the **same roll-up-by-destination** conclusion we did independently.

---

## 6. Open questions / decisions still to make

- Minimum-viable hook subset for v1 (vs full set) — awaiting external AI follow-up.
- Off-the-shelf path (Inspektor Gadget / bpftrace) for v1 vs custom eBPF?
- Fail-safe when eBPF won't load / kernel too old: **refuse to run with capture ON**, or degrade? (lean: refuse, given the hard reliability requirement).
- Exact compact drained-row schema (rollup rows + N detail rows).
- Testing strategy with synthetic harness only (D-0002: no real data to doers).
- Fate of existing binary-evidence pipeline (.fev, evidenceformat/evidencestore) + T-0107/8/9 under the new model — the full-packet pipeline may become unused or optional.
- Build language: Go (cilium/ebpf) fits the agent; confirm.
- Future (operator-flagged): revisit **exact** local-vs-remote drop attribution.

---

## 7. Follow-up prompt sent to the external AI (continue from its answer)

```
Good, thanks. Now help me keep this as simple and robust as possible for a FIRST version.
Assume: Linux kernel 5.15+, agent runs as root, capture is default-OFF and enabled per
run, and the goal is only a per-command connection-OUTCOME summary (not forensics).

1. Minimum viable version: smallest subset of the hooks that still gives connections +
   outcome (established/refused/timed-out/failed-locally) + hostnames + rough bytes? What
   do we lose by dropping each hook we leave out?
2. Before writing custom eBPF: off-the-shelf path good enough for v1 (Inspektor Gadget,
   bpftrace, Tetragon), or do per-run scoping + kill-tree + rollup force custom code? Be
   concrete about what off-the-shelf can't do.
3. Realistic effort + the 2-3 riskiest parts (CO-RE portability, sock_ops outcome state
   machine, SNI parsing). Where do people get this wrong?
4. Fail-safe if eBPF fails to load / kernel too old: REFUSE to start with capture-on, or
   degrade? Safest given "if it made a connection, it must be captured"?
5. Testing: prove outcome classification with ONLY a synthetic harness (no prod traffic).
   Minimal setup?
6. Exact compact schema for rows drained every 1-2s (field list): per-(destination,outcome)
   rollup + the few detail rows.

Environment confirmed: commands use only ordinary TCP client connections + DNS (UDP/53);
no QUIC, no raw/packet sockets, no docker/systemd-run. DNS is normal UDP/53 traffic
(visible, not systemd-resolved varlink). So assume the plain cgroup+eBPF path with none of
the blind-spot cases — give me the minimal version for exactly this.
```

---

## 8. Where we are / Next

- [x] Requirements gathered from zero (section 3).
- [x] Workload characterized from real data (section 2).
- [x] Architecture direction chosen: per-run cgroup v2 + eBPF, kernel-side rollup, kill-tree on terminate, don't-trim + two timestamps.
- [ ] **PAUSED** for urgent other work.
- [ ] Get external AI's answer to the follow-up (section 7); fold in minimal-v1 scope + schema.
- [ ] Decide v1 scope, fail-safe behavior, schema, testing approach.
- [ ] Write the actual design doc + task brief(s); reconcile with T-0107/8/9 and the existing .fev pipeline.
- [ ] (Only run tasks when told.)
