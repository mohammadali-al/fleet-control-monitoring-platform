# Synthetic export fixture

From the T-0102 worktree root, run:

```sh
GOCACHE=/tmp/T-0102-review-cache go run ./workflow/tasks/T-0102-evidence-pull-carries-session-and-command/fixture -duration 90s
```

The process prints an ephemeral localhost URL, creates only an owned synthetic
temporary archive, and removes it on timeout or interrupt. Stop the process and
remove your owned cache after checking. This fixture calls the export functions;
it does not exercise production panel auth/routing. No workspace initialization,
remote account, configured data, real capture source or external service is used.

`requests.http` saves JSON/CSV/PCAPNG cases. With Postman CLI 1.77, substitute
the printed URL and use the saved assertions locally:

```sh
postman request GET 'http://127.0.0.1:PORT/api/evidence/export?format=json&machine=fixture-machine' --no-report-events --script-post-request @workflow/tasks/T-0102-evidence-pull-carries-session-and-command/fixture/assertions.js
```

JSON keeps packet rows and adds nullable `command`; CSV appends one `command`
column (blank for both unavailable and known empty commands). PCAPNG contains
JSON session/command metadata in the SHB, including `session=zero`. The existing
Go export and synthetic mTLS tests remain the authoritative automated checks.
