# Changelog

## [1.1.41] - 2026-12-25
### Security
- Hardened native `fastamt` Fake-TLS ClientHello parser (`extractClientHelloSNI` returning `(string, bool)`).
- Enforced explicit `firstByte == 0x16` TLS handshake record check.
- Validated and clamped `replayCache` capacity (`maxSize >= 1`).
- Enforced `0600` permissions on `-secrets-file` and added connection limiter (`-max-conns`).
- Added unit, integration, race, and 2-minute fuzz tests for `cmd/fastamt`.
