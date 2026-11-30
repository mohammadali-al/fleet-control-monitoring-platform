# Fleet main server — ops cheatsheet

Quick commands for operating a deployed Fleet main server (run as root). See
`deploy/README.md` for the full install/upgrade/uninstall flow.

## Upgrade

```bash
# Normal upgrade (self-updates the script first, converges VM/Grafana, rolls back on failure):
sudo /usr/local/lib/fleet/upgrade-server.sh

# If the LOCAL copy is stale (predates a bundled component) — run a FRESH copy from GitHub once;
# it installs missing components AND overwrites the local script so future runs are correct:
curl -fsSL https://raw.githubusercontent.com/mohammadali-al/fleet-control-monitoring-platform/main/deploy/upgrade-server.sh \
  | sudo bash -s -- --skip-proxy      # --skip-proxy = fleet-server + VM/Grafana only, leaves the proxy untouched
```

## Service health

```bash
systemctl status fleet-server fleet-victoriametrics fleet-grafana fleet-proxy --no-pager
systemctl is-active fleet-victoriametrics          # expect: active
curl -fsS http://127.0.0.1:8428/health             # VictoriaMetrics (monitor store) — expect: OK
curl -fsS http://127.0.0.1:3000/grafana/api/health # Grafana
/usr/local/bin/fleet-server --version
journalctl -u fleet-server -f                       # live logs (also -agent not applicable; agents log via their own journald)
```

## Disk — what's using space

```bash
df -h /
sudo du -xh --max-depth=2 /var 2>/dev/null | sort -h | tail -20
du -sh /var/lib/fleet-server /var/lib/fleet-victoriametrics /var/lib/fleet-grafana /var/backups/fleet-server 2>/dev/null
```

Typical big consumers: `/var/lib/fleet-server` (evidence archive — retention "forever", only grows),
`/var/backups/fleet-server` (pre-upgrade rollback snapshots — accumulate, not auto-pruned),
`/var/log/journal` (systemd journal).

## Free up disk

```bash
# Old upgrade backups are pre-upgrade ROLLBACK snapshots — safe to delete; you only lose rollback
# to those older versions (live data/config/CA/evidence are in the active /var/lib/fleet-server).
ls -1 /var/backups/fleet-server/ ; du -sh /var/backups/fleet-server/* 2>/dev/null   # inspect first
ls -dt /var/backups/fleet-server/upgrade-* | tail -n +2 | xargs sudo rm -rf          # keep newest, delete rest
sudo rm -rf /var/backups/fleet-server/auth-check.*                                   # stray temp dirs

# Trim the systemd journal:
sudo journalctl --vacuum-size=500M
```

## Auth / sessions (Authelia + Redis)

```bash
systemctl status fleet-authelia fleet-redis --no-pager 2>/dev/null \
  || docker compose -f /opt/fleet/proxy/compose.yml ps        # depending on proxy mode (native vs docker)
# Sessions persist in Redis (T-0091). Config: /etc/fleet-server/install-answers.env, Authelia config under the proxy dir.
# session.expiration 8h / inactivity 1h.
```

## Backup server (storage-only replica)

Added via the panel (username + password + IP); replication is **additive, checksum-verified over SSH**,
and **never deletes**. It is a copy of the main-server archive, not a standby control plane.

## Agent control (from the panel)

- **Stop**: disables the service on the machine (stays down through reboot until `sudo fleet-agent start`).
- **Detach**: revokes the machine's certificate and forgets it (re-adding needs a fresh token).
- **Update / Cancel / Retry** and **Force reboot** (typed-confirm): per-agent on the Machines page (T-0093).

## Known gaps (future tasks)

- `upgrade-server.sh` does not prune old `/var/backups/fleet-server/` snapshots (should keep last N).
- Evidence archive growth is unbounded (retention "forever") — pull-then-verified-prune policy is the planned fix.
