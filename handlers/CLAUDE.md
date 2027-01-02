# handlers/

The starter handlers: one program `handlers/cmd/agent-loop-claude` with private packages in `handlers/internal/`.

- They may import only `contract/` from this module, and nothing outside `handlers/` may import them; `handlers/imports_test.go` enforces both (D34).
- They are a handler like any other: they never write to GitHub.
- Their tests use a fake `claude` binary, never the real one (the live test needs `AGENT_LOOP_LIVE=1`). Run them with `go test -race -count=1 ./handlers/...`.
- Their own docs, plans and work plans are in `handlers/docs/`.
