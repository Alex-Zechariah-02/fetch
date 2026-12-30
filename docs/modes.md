# Running without the gateway, and moving behind it

Back to the [README](../README.md).

## Standalone (unprotected)

```
go run ./cmd/demo up -standalone
```

- Runs the shop, the four APIs and Accounts with no gateway, to show the application before it is protected.
- It needs no APIWard checkout.
- The demo process listens on the shop's address (`http://127.0.0.2:9480/`), serves the shop and forwards each API path to its service.
- **Nothing is checked:** it copies the `sub` and `roles` claims of any bearer token into the identity headers the services read, without verifying the token, so a token with made-up roles is believed; only identity headers sent by the client are discarded.
- Never use this mode to protect anything.
- Each run makes a new folder `standalone` in the demo home with a new signing key; tokens from an earlier run stop working.
- `-fresh` and `-apiward` are refused with `-standalone`.

## Built-in protection

```
go run ./cmd/demo up -local
go run ./cmd/demo block -local [-unblock] cust-002
```

### What each API checks

- Runs the shop, the four APIs and Accounts with no gateway, each API checking every request itself before its handler runs: the RS256 token Accounts issued (one `Bearer` field, header members `alg`, `kid` and `typ` only, issuer `fetch-accounts`, audience `fetch-gateway`, expiry and not-before with 60 s leeway, as the gateway allows by default), the roles its own operation table permits, a blocked-accounts list, a weighted sliding-window rate per operation (per account, or per client address for public operations), and the request body's size, media type, content encoding (identity only), strict JSON and schema.
- Before the handler runs, each API writes the admission to its own security log (`<api>-security.log`) and waits until the file is synced; if it cannot, the request is refused with 503. A disk that blocks a write counts as failed after 2 s: once the oldest waiting record has made no progress for that time, every request is refused at once until the write returns. Outcomes and control refusals (token, roles, blocked account, rate, body) are logged one record each.
- Refusals no control decides (a target not in origin form, a tunnel or upgrade, a path that is not canonical, no such path or method, overload) are counted instead, as the gateway does: one `audit.ingress_summary` record a minute with the counts by reason and the 16 busiest client addresses.
- Past 1,024 requests in flight an API refuses `503 overloaded` with `Retry-After: 1` before checking the token (the gateway's default `data.max_in_flight`).
- In a checkout load run at a constant arrival rate the checkout rate rule refuses first: 10 checkouts per account per minute allow about 1,666 per second with 9,999 accounts, and on a 6-core host the cap was not reached at 1,600 per second.
- The cap refuses before any rate rule whenever more than 1,024 requests are in flight at once: a burst of concurrent requests can reach it (1,025 checkouts from distinct accounts sent together), and so can requests that stay in flight far longer than usual, such as while the security log writer stalls.
- A public operation counts an IPv6 client by its /64 (the gateway's default `ipv6_rate_prefix`); the log keeps the exact address.
- A rate refusal (429) carries `Retry-After` with the seconds until the next request is admitted; every 503 carries `Retry-After: 1`.
- An API holds at most 32,768 rate counters (the gateway's default `rate_counters`); a full table refuses a new key `503 gateway_unavailable`.
- `GET /guard` on the API's control listener reports the requests in flight, overload and full-table refusals, rate counters held, records lost and the log's size.
- Each API holds the lock file `<api>-security.log.lock` beside its security log while the log is open, after resolving links in the parent folder. Both files must be regular single-link files on a local file system (links, reparse points and hard links are refused). A second process started on the same folder for the same API refuses to start ("security log ... is held by another process") before it opens the log, so it cannot cut records the running process wrote. Ownership is released only after both the writer and the archiver have returned. If the log's folder or its lock file is replaced while the API runs, the API changes nothing in the new place. It refuses requests, keeps its records and looks for its own folder and lock once a second.
- Before an API changes anything in its log, it reads the newest record of the active file, or of the newest rotated file in the log folder and the archive that holds a readable record when the active file is missing or holds none. A rotated file that is there twice, plain and compressed or in both folders, counts with each of its copies. A record with a `schema` field comes from a later version of Fetch, whose log this version cannot continue. The start then ends with status 1 and `security log <file> has schema <n>, which this version cannot continue`, and no log file changes. To go back to this version, first move the log and its archive away, or restore both from before the upgrade. Damaged records are skipped, and a damaged compressed file is read up to its damage. While the system cannot read the newest rotated file, the log stays closed (next point). An archive folder that cannot be listed does not matter.
- An API also starts when it cannot open its log, such as for a missing permission or a disk error. It then prints the cause, answers every guarded request with 503, reports `log_failed` as true on `GET /guard` and tries again one second after each attempt has ended. It needs no restart once the cause is gone. If another process takes the lock meanwhile, the API waits for it in the same way and changes none of its files. If an attempt finds a log of a later version or an unsafe file, the API ends with status 1. Before the first record, an API syncs what its log already holds. A file that fails this sync is replaced like one that failed a write.
- Each security log rotates at 64 MiB to a name holding the UTC time (`<api>-security-2026-11-20T08-22-33.123.log`), as the gateway's does. A background task compresses each rotated file (gzip, `.log.gz`) into the archive folder, records `log.archived` and only then deletes the original. The API deletes an original only when its copy is proven, and copies nothing while the original cannot be deleted, so a file that another program holds is archived once that ends. A damaged compressed copy is made and recorded again. A file that is damaged, cannot be read or finds a different file at its name stays in the log folder and replaces nothing: the log names it and says what to do. It is tried again after 10 s, then after twice the last wait, at most 10 minutes. The files after it are archived meanwhile. A crash can leave an unfinished copy `<file>.<number>.tmp`; the next copy of that file deletes it.
- A compressed file is one gzip member. The gateway's compressed files hold one member for each MiB. RFC 1952 allows both forms, and `gzip -dc` reads both. The header comment has the same four fields in both logs: `first`, `last`, `sha256` and `bytes`.
- Each API's archive holds at most 2 GiB (`-local-security-archive-bytes`), so the five APIs together keep the gateway's default 10 GiB; over that, the oldest file is deleted after a `log.evicted` record (name, size, SHA-256, first and last record times). The log folder keeps at most 8 × 64 MiB not yet archived.
- Below 10 % free space on the log or archive disk the oldest files are evicted early, each recorded first. A 64 MiB reserve budget is split into `<api>-security.reserve` (general writes, 63 MiB) and `<api>-security.evict.reserve` (1 MiB, used only to write `log.evicted` records while admissions are refused for want of space); each is made again a minute later once there is room.
- A failed write or sync replaces the active file without a restart: the batch is refused, the file is kept under its rotated name, and `log.recovered` (reason `sync_failed`) names it; a full disk with no reserve left refuses requests (`log.recovered`, reason `storage_space`). The API tries again one second after each attempt has ended, also without a request. Requests are refused only while no record can be saved.
- When a rotation fails, the API keeps writing to the active file and tries the rotation again at each later write. At twice the rotation size, the file is replaced as after a failed write. The gateway replaces its file at the first failed rotation. An API writes only to a file of its own: while another program's file stands at the log's path, that file stays as it is and every request is refused.
- `-local-security-when-full refuse` deletes nothing: archiving stops at the archive's bound, and once the log folder is full every request is refused until files are moved away or the archive has room again. If that folder can no longer be listed, the API prints the cause once.
- At a stop, an API first ends its connections, which takes at most 5 s. Then it has 5 s to finish the rest. It answers each new guarded request and each new blocked list with 503, lets the requests inside end, saves their records and the last summary of refusals, ends the archive task after its current step, closes the log and releases its lock. Past the 5 s it ends with an error (`stop incomplete`) that names the step it waits for, the requests that have not ended, the records not confirmed saved and whether the archive task still works. The lock stays held until nothing can change the log any more. A stop is also incomplete when a record that the log owed was lost while the API ran, such as the outcome of an admitted request: the error gives its kind and count.
- If the archive folder fails (full, missing, no permission), the API prints the cause once, and files are compressed in the log folder instead and move once it works. A folder that takes small files and no copy fails too: the copies of two files in a row fail, or one finds no space. It works again when a copy does. `GET /guard` on the control listener reports `log_archive_ok`, `log_archive_bytes`, `log_pending_files`, `log_free_bytes`, `log_reserve_bytes` (the sum of both reserve files), `log_evictions`, `log_recoveries` and `log_slow_saves` (saves over 100 ms).
- Each API knows its archive folder by a random ID in the file `.fetch-archive` there, which the file `<api>-security.archive` in its protection folder repeats with the archive's path. While the two differ or the first is missing, the archive is away: the API stores, evicts, deletes and counts nothing in that folder, prints once what to do, and `log_archive_ok` is false. So once an API has used an archive, it does not take the empty mount point of the disconnected disk for it.
- To use a new disk or an empty folder at the same path, stop the API, connect the disk, delete `<api>-security.archive` in the protection folder and start the API: it then uses the folder at the path as its archive. A changed `-local-security-archive` needs no deletion. While the log's disk is full, an API that has no `<api>-security.archive` yet cannot begin to use an archive: free a few KB there first.
- On Windows the security log's rotations, reserve files and `blocked.json` replacements are written through to disk before the API goes on; an archive or compressed copy is flushed after it gets its name. A removed file is on disk only once NTFS writes its log, so after a power cut a security log file already archived or evicted can appear again in its folder.
- Sizing (measured, 750 requests/s with refusals, WSL 2): the busiest API writes about 0.48 MiB/s; a 64 MiB file compresses to about 3.9 MiB (ratio 16.6), so 2 GiB holds about 520 files, about 19 hours at that rate.
- A logged method is cut at 32 bytes and a path at 512.
- Each run starts empty logs in a new folder (see below).
- Identity headers sent by a client are discarded, and Accounts verifies the token itself for `refresh` and `me`.
- Refusals use the services' error form with the gateway's codes (`unauthenticated`, `forbidden`, `account_blocked`, `rate_limited`, `bad_request`, `payload_too_large`, `unsupported_media_type`, `overloaded`).

### How it runs

- The demo process only routes each API path to its service with the caller's token, dials the services from loopback address `127.0.0.3` and names the caller in `X-Forwarded-For`.
- An API trusts `X-Forwarded-For` only from the address given by `-local-security-trusted-proxy` (`127.0.0.3` under `demo up -local`, empty by default so no peer is trusted), so its public limits count each visitor; any other peer counts as itself. Known limit: another process on the same host could choose `127.0.0.3` as its source address.
- Each run makes a new folder `local` in the demo home with a new signing key and its public key, the list `block -local` last wrote (`blocked.json`, empty at start), and one subfolder per API holding that API's own trusted key set (`keys.json`), its own `blocked.json` and its security logs.
- `block -local` replaces `local/blocked.json` whole and then each running API's list through its control listener; every API is tried and each one that did not take the list is named.
- An API writes each list it takes to the `blocked.json` in its own subfolder (a new file renamed over the old, then synced) before it is in force: no two APIs write one file, and an API restarted within a run keeps its list; the next `up -local` starts a new folder with no blocked account.
- The record `blocked.replaced` of each replacement holds `accounts` (the number of blocked accounts) and `sha256`, the SHA-256 of the `blocked.json` it wrote, but no account ID. Two lists of one length leave records that differ.
- Changing a role, a rate or a schema means editing `internal/services/rules.go` and restarting the APIs; a new signing key means restarting every API.
- `demo up -role fetch -local` runs the same checks on a Fetch host's `-bind` address over TLS, without the demo's proxy, for measurements ([programs.md](programs.md)).

## Moving the APIs behind APIWard

- Each API has an OpenAPI 3.1 description in `openapi/`: `inventory`, `orders`, `reports`, `support` and `accounts` `.openapi.yaml`.
- They describe the endpoints, sign-in, query parameters and request bodies, and carry Fetch's own `x-fetch-roles` and `x-fetch-access` members.
- APIWard's schema checks cover headers and request bodies, not query parameters: the import report lists each query parameter as not enforced, and the service itself refuses an unknown or invalid one (`400 invalid_query`).
- APIWard's import passes `x-fetch-*` members through unread and takes no roles or rate limits from a description, so an administrator sets those in the Dashboard.

```
go run ./cmd/demo migrate -out <new-policy-file>
go run ./cmd/demo policy stage -dir <home>/state -file <new-policy-file>
```

`migrate` builds the gateway from the APIWard checkout and runs `apiward policy import-openapi` once per API, onto a base that holds the services' addresses, the roles and the shop's pages, and writes one policy file; it stops if any endpoint is refused. Staging saves it as a draft change in the running gateway; in the Dashboard, give each endpoint its roles and rate limit, put the change on trial and keep it. `-openapi <folder>` reads the descriptions from another folder, such as a copy from the Fetch host; `-fetch <ip>` builds onto a gateway host's base, whose services are on the Fetch host over TLS ([hosts.md](hosts.md)), and the file is then staged with `-dir <home>/gateway`. On any other gateway, copy the descriptions there and run `apiward policy import-openapi` directly; it reads only the files it is given.
