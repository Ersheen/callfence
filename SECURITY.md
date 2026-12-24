# Security Policy

CallFence is an experimental local demonstration, not a production security boundary. Do not send real customer messages, credentials, or personal data through it.

## Reporting a vulnerability

Please do not report suspected vulnerabilities in a public issue or include secrets, raw customer data, or exploit payloads that affect a third party.

When this project is published, use the repository's private vulnerability reporting feature (GitHub Security Advisories) if available. Until then, contact the maintainer privately through a verified contact channel associated with the repository. Include:

- affected version or commit;
- a concise impact description and reproduction using synthetic/local data;
- any relevant logs with credentials and personal data removed.

There is no supported release or guaranteed response time yet. Please allow the maintainer a reasonable opportunity to investigate and coordinate a fix before public disclosure.

## Scope and limitations

The project does not protect against a compromised host, malicious or compromised reviewer, direct access to either SQLite database, stolen tokens, or a malicious helpdesk. Its listener is intended for loopback-only local testing.
