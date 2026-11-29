# T-0091 — brief audit

2026-11-29 · independent read-only audit · facts verified against f7a114c.

The brief's cited code facts hold. The following are acceptance clarifications within its
existing lifecycle/preservation scope, sent to the doer before review:

1. Update the active Docker Compose file, not only its example, when migrating to Redis. Do not
   select `redis:6379` without actually provisioning the service; preserve unrelated custom fields.
2. Account for package-manager maintainer scripts starting distribution Redis. Preserve existing
   host-service state and test/refuse installation consistently with package-consent rules.
3. Test the effective manual override host, port and database together. Readiness of an unused
   managed socket does not establish readiness of the existing localhost:6379/database-15 fix.
4. Track prior Fleet Redis existence, active and enabled states for rollback. Handle failures in
   provisioning/write/start steps, not only health checks. Remove newly introduced owned resources
   when appropriate; preserve persistent data and never snapshot shared host Redis.
5. Verify persistence by writing in database 15, restarting gracefully and reading the value.
   Check the actual container identity can write its dedicated subtree without changing sibling
   users, secrets or certificate permissions.
6. Do not run the absolute-path upgrader against the workstation as a fixture test. Use isolated
   helpers or a disposable filesystem. Run the new deployment test explicitly during review;
   `scripts/test.sh` currently covers Go packages only.

No production data, credentials or services were accessed during this audit.
