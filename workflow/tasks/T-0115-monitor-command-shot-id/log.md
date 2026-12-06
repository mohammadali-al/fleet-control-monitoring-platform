# T-0115 log

Stamped one "shot-"+NewSessionID id per POST /api/commands (before the machine loop), threaded SubmitRequest.Shot -> RunPayload.Shot (omitempty) -> Entry.Shot -> Command.Shot -> monCommand.Shot. Chose the Entry-carried approach (not a session->shot map) so finished history keeps the id with no extra bookkeeping; cloneCommand copies it as a plain string. Shells and direct Submit calls leave it empty. New test internal/panel/shot_test.go. build, server, agent tests pass.

<!-- wf: commits=5a168d1 left=- tests=server:pass,agent:pass blocked=no -->
