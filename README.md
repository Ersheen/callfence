# CallFence

A local demonstration of approving one exact MCP reply for later execution. A trusted single-step prompt has little need for this design. The interesting case is an untrusted client that can resubmit after human review.

## Try it

With Go toolchain auto-selection enabled run **go run .**. It starts two loopback MCP servers with independent in-memory SQLite databases, reads ticket 41, simulates review and delivers one reply. See [demo.txt](demo.txt) for a captured run. No email leaves the machine.

## Persistent exercise

1. Use a private, unsynced directory for state. Build with **go build -o callfence.exe .**. From the state directory run the executable with **serve** and distinct, random CALLFENCE_TOKEN and CALLFENCE_REVIEW_TOKEN environment variables (at least 24 characters). Set CALLFENCE_TENANT and CALLFENCE_REVIEW_TENANT to the requester and reviewer tenant IDs (both default to `A`). Keep the reviewer secret out of the client environment.
2. Connect a Streamable HTTP MCP client to http://127.0.0.1:8141/ using the requester bearer. Its server-side lifetime is one hour. Try read_ticket with {"ticket_id":"41"} or "77" (tenant B).
3. Call post_reply with {"ticket_id":"41","message":"Hello"}. Copy the approval ID.
4. In a trusted terminal with only the reviewer token run **callfence.exe show ID**, inspect the escaped payload and expiry, then **callfence.exe approve ID** within ten minutes (or **callfence.exe deny ID** to reject).
5. Resubmit the exact call with {"io.github.ersheen/approvalId":"ID"} in params._meta. The worker processes the outbox. Check **show ID**. Repeating a consumed ID only returns status.

## Independent helpdesk exercise

1. Use private, unsynced directories for each process.
2. In one terminal, set `CALLFENCE_DESK_TOKEN` to a distinct random 24-character secret and run `callfence.exe helpdesk`.
3. In another terminal, set `CALLFENCE_DESK_URL=http://127.0.0.1:8142/`, `CALLFENCE_DESK_TOKEN` to the same helpdesk secret, and run the normal `serve` command with distinct requester/reviewer secrets.
4. Use the gateway and reviewer commands as above. The helpdesk runs in a separate process and has an independent SQLite database.
5. This verifies process-level lost-response behavior only; it is not a host isolation boundary and does not protect against an agent that can read both process databases.

## Verification

Run **go test -v ./...**, **go test -race ./...**, and **go vet ./...**. For fuzzing use **go test -fuzz FuzzParse -fuzztime 30s**. The race detector on Windows needs a compatible C compiler.

TestComparison uses a disposable receiver. Compare **go test -v -run TestComparison -args -mode=confirm** with **-mode=bound**. The test-only **-disable=message** option substitutes the weak comparator on the selected scenario and should fail that test. It is a scenario switch, not an isolated mutation of production checks.

TestCrash exits child processes with CALLFENCE_CRASH_AT set to before_commit, after_commit or after_send. Never set this during normal use. TestClaim runs 50 concurrent retries. TestLatency measures the internal claim including fresh MCP tool listing and ticket resolution, excluding reviewer time, ingress and delivery. On Windows amd64, 8 logical CPUs, Go 1.27.0, 100 sequential in-memory samples gave p50 4.28 ms, p95 8.17 ms and p99 9.75 ms. These are local measurements only.

See [trust assumptions](THREAT_MODEL.md) and [security reporting policy](SECURITY.md). AI-assisted implementation.

## Verification status

The latest local source-copy checks on Go 1.27.5 passed `go test ./...`, `go test -race ./...`, `go vet ./...`, and `go build`. Staticcheck and govulncheck were not completed in that check, and hosted CI has not been verified. The earlier govulncheck binary scan does not cover later changes.

The seven-case comparison accepted the valid reply in both modes. Bound blocked six additional sends (editing, swapping, recipient drift, replay, expiry, definition drift). Confirm allowed all six. Each corresponding test-only scenario substitution triggered the expected failure. These observations apply only to these fixtures.
