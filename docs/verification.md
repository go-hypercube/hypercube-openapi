# Verification

Validated against core revision `1d3273db21cf29ad28da96b242f773ddebcf02cf`.

After the final Go changes, all of the following passed:

- `go mod tidy` (reviewed module/checksum graph)
- `make fmt`
- `make test`
- `make lint` (0 issues)
- `go test -race -count=1 -timeout=5m ./...`
- `make ci-check` (1 workflow job)
- `make ci-test` (1 workflow job)

The local CI checker permits an unborn repository snapshot so bootstrap changes
can be verified before the first commit. Final compile-check logs and revision
manifests are in `/tmp/hypercube-ci-9orx9q83`; runtime logs and manifests are in
`/tmp/hypercube-ci-kon74aud`. Direct check logs use the
`/tmp/openapi-companion-*-handoff.log` names.

Read-only shared caches and sandbox quota exhaustion affected earlier attempts.
Successful checks used disposable `GOCACHE`, `GOPATH`, `GOMODCACHE` and lint caches
under `/tmp/hypercube-openapi-*`, retaining module checksum verification.

Before GitHub CI can run, publish the new repository and make the pinned core
commit available remotely. No repository publication or branch push was performed.

## CI convention alignment

The workflow now follows the existing repositories' PR event filters,
concurrency cancellation, approval environment policy and final `CI` result.
Tests and lint both depend on approval; failed, skipped and cancelled jobs do
not satisfy the final check.

After the workflow changes, `make ci-check` and `make ci-test` both passed against
the pinned framework revision above. Logs and exact revision manifests are in
`/tmp/hypercube-ci-w2zd4oc2` and `/tmp/hypercube-ci-9wmypinm`. YAML dependency
structure and the final jq gate's success/failure/skip/cancellation behavior
were also checked locally. The local checker does not execute GitHub environment
approvals or the golangci-lint action.
