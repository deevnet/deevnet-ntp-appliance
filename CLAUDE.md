# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Overview

`deevnet-ntp-appliance` is the console of Deevnet's GPS time server (ADR-0059, the NTP Appliance
roadmap item in deevnet-docs). It samples chronyd and gpsd on the server, keeps 30 days of history
in SQLite on the card, and serves a read-only HTTPS page and API (`/api/v1`) on the LAN. One static
arm64 binary, with the page embedded.

## Commands

```bash
make test       # go test ./...
make vet        # go vet ./...
make build-pi   # static linux/arm64 binary in bin/
make dist       # release files in dist/ (CI, on a tag)
make stage VERSION=vX.Y.Z   # on the Builder: fetch the release, check it, stage it
```

## Rules that are easy to get wrong

- **The console can never change the time service.** chrony is read through its command port,
  which takes monitoring commands only. Never switch to chrony's Unix socket or add the
  `_chrony` group: the socket takes control commands too. gpsd gets the `?WATCH` request and
  nothing else (`TestFollowerSendsOnlyWatch`).
- **Everything served is GET.** No route changes the appliance, which is why there is no login.
  Settings, and the login they need, are v3 (`TestReadOnly`).
- **`/api/v1` is a promise.** Add fields freely; never rename, remove or retype one. A breaking
  change is `/api/v2`, beside it.
- **No certificate, no console.** Never add plain HTTP or a self-signed fallback (ADR-0059 §6).
- **No position, anywhere.** gpsd's latitude, longitude and altitude are never kept, served or put
  in a test fixture. The repository is public and the page is open to the LAN; fixtures use made-up
  coordinates.
- **Writes to the card stay batched.** Minutes are written every 5 minutes, events as they happen
  (they are rare). Don't add per-sample writes.
- **The page loads nothing from outside.** Every asset is embedded; the CSP is `'self'` only.
  Data from the API goes into the page with `textContent`, never `innerHTML`.
- **chrony 4's source states** are not the client library's names: use `chrony.StateName`.
- **Standard library first.** The dependencies are the chrony protocol (facebook/time) and SQLite
  (modernc.org, pure Go, so the binary stays static). Don't add a router, a logging framework or a
  chart library.
