# CallFence Phase Audit

This audit records implementation state against the source plan. It does not declare a production security boundary.

| Phase | Status | Evidence | Remaining gap |
|---|---|---|---|
| 0 Skeleton | Implemented | MCP helpdesk, seeded tickets, scripted demo, one-command demo | No public release packaging |
| 1 Gateway | Implemented | Bearer auth, tenant scoping, unknown-tool denial, strict raw argument parsing | Independent identity configuration is still limited |
| 2 Binding | Implemented | Canonical arguments, integer limits, definition hash, field-level mismatch checks | No formal external trust-store verification |
| 3 Approvals | Implemented | Pending/approved/denied states, reviewer CLI, decision log, expiry, digest pinning | Reviewer authorization is static and tenant-scoped only; no OAuth |
| 4 Delivery | Implemented | Outbox, bounded retry, idempotent independent helpdesk, crash tests, reconciliation | True host failure and distributed failover are unimplemented |
| 5 Evaluation | Implemented | Confirm/bound scenarios, test-only protection switch, latency and concurrency tests | Machine details and end-to-end latency exclude review/delivery |
| 6 Publish | Partial | README, threat model, security disclosure instructions, demo transcript, CI workflows, AI-assistance disclosure, fresh source-copy checks | Public release, hosted CI verification, reproducible Staticcheck/govulncheck in this run, and recorded video |

## Verified behaviors

- Cross-tenant reads and writes are denied.
- Approval payload changes and recipient/ticket/definition drift are rejected.
- Concurrent claim attempts have one winner.
- Retry and crash states are exercised.
- The independent receiver test verifies idempotency after a lost delivery response.
- `go test`, race detection, vet, and coverage pass locally.

## Release exclusions

CallFence is a local software demonstration, not a production authorization service. It does not protect against a compromised gateway host, reviewer abuse, OAuth absence, secret theft, disk loss, or an agent with direct database access.
