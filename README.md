# deevnet-ntp-appliance

The console of Deevnet's GPS time server: a read-only HTTPS page and API showing whether the
server's time is good and how it has done over 30 days. It runs on the server itself and needs
nothing else from the site. The decisions behind it are
[ADR-0059](https://docs.deevnet.net/docs/architecture/decisions/substrate/0059-ntp-appliance-reports-on-itself/);
the project is the [NTP Appliance](https://docs.deevnet.net/docs/roadmap/stratum1/) roadmap item.

## What it does

- **Samples chronyd and gpsd every 16 seconds**: chrony through its command port on localhost,
  which answers monitoring requests only, and gpsd's JSON on port 2947, to which it sends only the
  request to stream reports. It cannot change either.
- **Judges each reading green, amber or red.** Green is a 3D fix, the pulse selected, stratum 1 and
  the pulse's standard deviation under 5 µs; amber is no fix while the pulse holds, or 5–50 µs;
  red is the pulse not selected, chrony unsynchronised or not answering, or over 50 µs.
- **Counts the pulse's edges itself.** The kernel's counter for `/dev/pps0` should rise by one a
  second. Many more is a loose wire picking up mains hum, which chrony averages to about zero and
  keeps selected; none is no pulse. Either is red, and logged as a `signal` event.
- **Shows the chain from the GPS to the clock, link by link.** gpsd reporting; the pulse on the
  wire; chrony answering; gpsd still passing the time of day to chrony (it can stop while still
  reporting); and chrony still taking pulse samples (chrony keeps a pulse as its reference after
  its samples stop, coasting on the last, for about 70 minutes on the `pi-ntp` image). A broken
  link is red, and named.
- **Keeps the last hour in memory and one row a minute in SQLite**, written in batches every 5
  minutes and deleted after 30 days. Every change of state is an event.
- **Serves the console and `/api/v1` over HTTPS only.** Without its certificate it does not
  start. It picks up a renewed certificate without a restart.

It keeps no position: the antenna's location is not needed to judge the time, and the page is open
to the LAN.

## The API

Every route is `GET`, and the page is drawn from these same routes. The API is kept stable: a
change that would break a caller goes in `/api/v2`, beside it.

| Route | Returns |
|---|---|
| `/api/v1/state` | The latest reading: health and its reasons, chrony's tracking and sources, the fix |
| `/api/v1/series?range=1h\|1d\|30d` | Offset, jitter and frequency, each as minimum, median and maximum: every reading for 1h, minutes for 1d, half-hours for 30d |
| `/api/v1/satellites` | The sky view: each satellite's PRN, elevation, azimuth, signal and whether it is in the fix |
| `/api/v1/clients` | The addresses that ask for time, from the root timer's files, and chrony's server counters |
| `/api/v1/events?limit=N` | Changes of state, newest first (1 to 1000, default 100) |
| `/api/v1/version` | The program's version, the API version and the retention |

Times are UTC (RFC 3339); offsets and deviations are in seconds; frequency is in ppm.

## The client list

chrony 4 answers `clients` and `serverstats` only on its Unix socket, which also accepts control
commands. So the console does not ask. A root systemd timer runs, every minute:

```sh
chronyc -c -n clients     > /run/deevnet-ntp-appliance/clients.csv
chronyc -c serverstats    > /run/deevnet-ntp-appliance/serverstats.csv
```

and the console reads the files. The mgmt role installs the timer.

## Running it

It is installed by the `pi-ntp` image (`deevnet-image-factory`) and kept current by the
`ntp_appliance` role in `ansible-collection-deevnet.mgmt`, which also install its systemd units.
Its flags, with their defaults:

| Flag | Default |
|---|---|
| `-listen` | `:443` |
| `-cert`, `-key` | `/etc/deevnet-ntp-appliance/tls/cert.pem`, `key.pem` |
| `-db` | `/var/lib/deevnet-ntp-appliance/history.db` |
| `-chrony` | `127.0.0.1:323` |
| `-gpsd` | `127.0.0.1:2947` |
| `-clients-dir` | `/run/deevnet-ntp-appliance` |
| `-pulse` | `PPS` (the name chrony gives the pulse's refclock) |
| `-nmea` | `NMEA` (the name chrony gives the NMEA refclock gpsd feeds; empty to skip that check) |
| `-pps-assert` | `/sys/class/pps/pps0/assert` (the kernel's edge counter; empty to skip the check) |
| `-interval`, `-flush`, `-retention` | `16s`, `5m`, `720h` |

## Building and releasing

```bash
make test        # go test ./...
make build-pi    # static linux/arm64 binary in bin/
```

A release is a tag: `git tag v0.1.0 && git push origin v0.1.0`. CI tests it, builds the arm64
binary, and attaches it and its sha256 to a GitHub release. On the Builder,
`make stage VERSION=v0.1.0` fetches that release, checks it, and installs it under
`/srv/deevnet-http/binaries/deevnet-ntp-appliance/`, where the image and the role take it from.
