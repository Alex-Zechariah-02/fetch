# Programs

The programs and folders of this repository, with their flags. Back to the [README](../README.md).

## cmd/services

- `cmd/services -service inventory|orders|reports|support -control-secret <service.secret> -keys <folder>` runs a Fetch business API, with independent authenticated receipts, state and reset.

### Receipts and addresses

- A service holds its newest 10,000 receipts of API requests and, apart, its newest 10,000 of internal calls (marked `internal`), so a report's page reads never push out API receipts; `GET /receipts` on the control listener lists both oldest first with `dropped`, the number of older ones let go since the last reset.
- Defaults honor `EAT_PORT_OFFSET`; `-listen` and `-control` select explicit loopback addresses.
- `-measure` turns on measurement mode, as under `up -role fetch` in [cmd/demo](#cmddemo); Accounts takes it too.
- The receipt of an internal call names the request that caused it (`request_id`). It is empty for work that no request caused, such as a release tried again, and for a caller without a service's key.
- A failed call to another service leaves a line in the caller's log (standard error) with its cause: time limit, no answer, refused key, server error or wrong answer. The same failure of the same call is logged at most once a minute.
- Orders uses `-inventory <http-origin>`, and Reports and Support use `-orders <http-origin>`, for authenticated internal calls.
- `-control-secret` names the bearer secret of the control listener only; it opens no internal endpoint.
- `-keys` names the folder of the internal call keys, one `<service>.key` per calling service: Orders, Reports and Support each send their own key in `X-Service-Key`.
- A service reads only the keys it holds: its own when it calls another service, and the key of each service that calls it (Inventory: `orders.key`; Orders: `orders.key`, `reports.key`, `support.key`; Reports: `reports.key`; Support: `support.key`).
- A callee knows the caller by its key and admits only the calls it makes: Orders at every Inventory internal endpoint, Reports at `GET /internal/orders`, Support at `GET /internal/orders/<id>`; another caller's key is `401 service_key_required`, a known caller at another endpoint `403 service_not_permitted`.
- A service refuses to start with a missing, extra, short or shared key.
- The control secret and each key file must be a regular file; on Unix it must be readable by its owner only (mode 600) and belong to the service's user or root.
- Started with neither `-local-security` nor `-gateway-key`, a service says on start that it is standalone (unprotected) and trusts the identity headers as sent.
- `POST /reset` on the control listener clears the data and the receipts; the service writes a line to its log (standard error) first.
- An Orders reset releases at Inventory the stock reservations its cleared orders held before it answers (3 s in all); one Inventory does not confirm is retried until it does. Other Inventory state is unchanged.
- Orders counts a release as settled when Inventory answers `200` or `409` (the reservation was already used by a delivery).
- A delivery whose reservation Inventory no longer holds (Inventory restarted or was reset alone) is recorded as delivered: no stock is left to use.
- Each Orders process names itself to Inventory at start; Inventory then releases the stock reservations held for any earlier Orders process and refuses that process's new ones with `409 owner_replaced`. Run one Orders process per Inventory.
- Inventory keeps a held reservation until Orders releases or uses it, at most 20,000 at once; past that a checkout is answered `503 inventory_unavailable`.
- A checkout's `Idempotency-Key` is kept at least a day while the service runs, so a retry replays the first answer; a server failure (5xx) is not kept, so a retry tries again.
- A checkout may name the total the customer agreed to (`total_sen`, 1 to 200000000). When the order costs another amount, Orders charges nothing, releases the stock and answers `409 price_changed` with the new `total_sen`; without the member the order costs what Inventory and the delivery fee say.
- Keys live in memory only: a restart or `POST /reset` forgets them, and a retry after it places a new order.
- A service's key memory holds at most 32 MiB of stored answers; past it the oldest are forgotten when old enough, and otherwise a new keyed checkout is answered `503 checkout_busy`.
- A rejected checkout (4xx after it ran, such as `insufficient_wallet`) is kept and replayed like a success, as Stripe does for requests that began executing; send a new key after fixing the cause.
- A report that reads several pages of orders starts again when a reset, a cancellation or the removal of old orders falls between them; after 4 s it answers `503 orders_unavailable`.
- Order lists are newest placed first; `/orders/merchant` pages like the other lists (`limit` 1 to 100, default 50 here and 20 elsewhere; `next` names the `after` cursor of the next page).
- An order list answer copies no other request's data and is encoded after the service lock is released; reads share the lock, so a long read never holds up another.
- A compensation that Inventory did not confirm (a stock release) is retried by a worker of its own, never by another request: each release repeats a failed call once without a wait, then waits one second, doubling to 30 seconds while it fails, so a failing release delays no other. At most 256 run at once, one per idle connection to Inventory. An idle worker wakes at most every 100 ms, so releases that fall due within that time start together.
- Order numbers continue after the seed's highest.
- The seed orders cover the 86 days ending two days before the service started, and four recent orders the day before, so the default 90-day report always shows them; every reset in one run gives the same seed.
- Support keeps at most 1,000 tickets, each with at most 20 messages; a reply past that is answered `409 ticket_full`.
- When a new ticket needs room, the oldest resolved ticket goes. With none resolved, the oldest ticket of the customer who holds the most goes, the new one counted.
- `/support/mine` and `/support/queue` page (`limit` default 50, `next`, `after`) and list ticket summaries: `message_count`, a `preview` of the last message (120 characters) and `updated_at`; the messages come only from `/support/ticket/{id}`.
- A ticket's `order` must be one of the customer's own orders, checked with Orders once when the ticket is opened: another customer's or an unknown order is answered `422 invalid_order`, and an Orders outage, or an Orders answer that cannot be read or names no customer, `503 orders_unavailable`.
- Support bodies may be up to 16 KiB, so every field fits at its declared length in any UTF-8 text.

### TLS

- With `-tls-cert`, `-tls-key` and `-client-ca` (all three, or none) the API serves TLS and admits only clients presenting a certificate issued by that CA; only then may `-listen` name an address other than loopback, and then it must.
- Inventory and Orders then also answer their `/internal/` endpoints, and nothing else, on `127.0.0.1` at the same port, where the other services' calls arrive; the TLS listener answers no `/internal/` path.
- On Unix the TLS key must be readable by its owner only, and the certificate and client CA not writable by the group or others; each must belong to the service's user or root.
- The API certificate, key and client CA reload automatically when any file holds other bytes, even with the same size and modification time (checked at most once a second); a failed reload keeps the previous files and logs the error.
- Every API listener reads at most 64 KiB of request headers, and a request body only for POST, PATCH and PUT, up to the largest body its operations take.
- The control listener is always loopback.
- Accounts takes the same TLS flags.

### Gateway assertion

- `-gateway-key <file>` (the JSON Web Key Set that `apiward jwks` prints; Accounts takes it too and requires the assertion for `refresh` and `me`, while signing in needs none) makes the API answer only requests carrying the gateway's signed `X-Gateway-Assertion` made for this service, valid for its 30 seconds with 5 seconds of clock difference allowed, and read the account and roles from it instead of `X-Gateway-Subject` and `X-Gateway-Roles`; anything else is answered `401 gateway_assertion_required`, while `/internal/` calls keep using the caller's key.
- `demo up` on one machine creates the gateway's assertion key (Ed25519, so the gateway signs EdDSA) and starts the four APIs and Accounts with its key set (signing in at Accounts stays directly reachable, as the demo commands sign in there); `-direct` lets the APIs also answer direct requests without the assertion, as the standalone condition of `cmd/measure` needs, and says "standalone (unprotected)" at start; without it a state folder lacking `assertion-keys.json` is refused (`demo up -fresh` creates the key set).
- After `demo up` confirms a new deployment's baseline policy it writes `baseline.confirmed` into the state folder; a later `demo up` whose gateway already has a policy but no such file asks for the administrator's password once, reads the gateway's status and finishes what is left: it activates and confirms the baseline when the confirmed policy is the deny-all policy of a new installation or the same deny-all policy after a recovery, refuses while an activation waits for its decision on the Dashboard's Changes page, and otherwise writes the file.
- A start (`demo up` or `demo run`) that finds the gateway in recovery after a database restore removes `baseline.confirmed`, so the next `demo up` checks the policy again; a policy that an administrator put in force after the recovery stays as it is.
- The two-host and container setups always require the assertion: `demo certs` writes the gateway's assertion key into the `gateway` folder and its key set into the `fetch` folder, and `demo up -role fetch` starts the four APIs with it, so a client certificate alone no longer reaches an API.
- The assertion must also name the request's own method and path, and the issuer `apiward`.
- An assertion can be replayed on the same method and path until it expires, at most 35 seconds; there is no one-time memory. Reading one needs the gateway-to-service connection, which mutual TLS protects in the two-host setup.
- On Unix the key set file must not be writable by the group or others and must belong to the service's user or root.
- The gateway key set reloads automatically when the file holds other bytes, even with the same size and modification time (checked at most once a second); a failed reload keeps the previous keys and logs the error.
- Refused assertions are written to the service's log, at most one line a second with the reason and the number refused since the last line.

### Built-in protection

- `-local-security <folder>` turns on built-in protection ([modes.md](modes.md)) with the trusted keys and blocked list in that folder; without it the API trusts the identity headers a gateway sets. On Unix the key set, public key and blocked-account files must not be writable by the group or others and must belong to the service's user or root.
- With it, `-local-security-trusted-proxy <IP>` names the one proxy address whose `X-Forwarded-For` header is trusted (empty by default: trust none; `demo up -local` passes `127.0.0.3`), `-local-security-archive <absolute folder>` (default `archive` in that folder) is where rotated security log files are compressed, `-local-security-archive-bytes` (default 2 GiB, at least 64 MiB) bounds them, and `-local-security-when-full` is `evict_oldest` (default: the oldest file is deleted after a record of it) or `refuse` (nothing is deleted; requests are refused once the log folder is full).

## cmd/accounts

- `cmd/accounts -control-secret <service.secret> -signing-settings <accounts.json>` runs Fetch Accounts; it makes and takes no internal calls, so it refuses `-keys`.
- The signing key is parsed once and reloaded when `accounts.json` or the key file holds other bytes than it parsed, so any replacement takes effect, even one that keeps the size and modification time; on Unix the settings must not be writable by the group or others and the key must be readable by its owner only.
- Password hashing and token signing run outside the service lock, so sign-ins use several processors and never hold up other requests.
- Signing settings contain `kid` and an absolute `private_key_file`. A `kid` has 1 to 64 letters, digits, `.`, `_` or `-` and starts with a letter or a digit. The keys file has the same rule.
- Only Accounts signs application tokens, which last 15 minutes.
- Account and signing secrets stay in the private demonstration state.

## cmd/demo

- `cmd/demo` builds, sets up and runs the full local stack with `up`.
- `up -role fetch -programs <folder>` runs the services, Accounts and shop already built in that folder instead of building them, as the container image does; `-measure` adds measurement mode, where each service keeps only answer counts per status with no cap (`GET /receipts` on its control listener) and Accounts and Orders also seed the customers `load-0001` to `load-10000` (`load0001@fetch.test`, demo password, full wallet), and Orders and Inventory keep their data from growing (Orders holds its seed orders and the newest 1,000 to 2,000 placed ones, and releases the stock a dropped order not yet delivered or cancelled still holds, each release as long after the drop as its order came after the oldest dropped one, spread over 30 seconds when the dropped orders came over a longer time, so releases follow the checkout pace, and a release that carries a wallet refund whose delivery outcome is unknown at once; checkout identities older than the newest 10,000 are forgotten at any age and could be used again; a released or delivered reservation's identity is forgotten by the same count, but never within a minute of its release or delivery); outside measurement mode the same bounds are 5,000 to 10,000 orders and 50,000 identities, and a checkout identity is forgotten only once a day old (at 200,000 younger ones a new keyed checkout is answered `503 checkout_busy`), below the 20,000 orders a report reads, so a long load run costs the same per request at its end as at its start and is not cut short by one account's rate limit; `prepare` gives a new gateway started from the APIWard image its administrator and baseline; `health` succeeds once every Fetch service's control listener on the host answers HTTP as that service (its refusal of a request without the control secret), the image's health check.
- `setup` writes `gateway.json`, complete baseline and deny-all policies, `service.secret`, a signing key pair and `accounts.json` into a new identified private directory, then installs the first administrator, `root`, whom the key and policy commands sign in as.
- `run` starts the five services and the gateway, serves the shop's built files on the website upstream (read once at start; browsers revalidate each file by its ETag), reports protected admission separately from listening and every later change of it, and stops its own children gracefully.
- `token -dir <state> -subject <id> [-ttl 15m]` is an optional client of Accounts for a seeded subject: it prints the account's token. It cannot change the fixed 15-minute lifetime, so `-ttl` accepts only `15m`.
- `up -role fetch -standalone` serves the APIs on the `-bind` address with nothing checked but the client certificate: they believe the identity headers a client sends. It exists to measure the unprotected floor; never use it to protect anything. Its `-certs` folder needs no `assertion-keys.json`.
- `up -role fetch -local` serves them on the `-bind` address with built-in protection ([modes.md](modes.md)), trusting the key Accounts signs with from the `-certs` folder, which needs no `assertion-keys.json`.
- Neither takes the gateway's assertion key, and each works with `-measure`.
- Without a gateway the banner names no shop address: the shop's pages load there, but nothing routes their API calls.
- `up -role fetch` refuses a `-certs` folder whose server certificate does not name `-bind`, was not issued by the folder's CA, or expires within a day; `up -role gateway` checks its client certificate the same way.
- `tokens -accounts IP:PORT -certs <gateway folder> -out F` signs in `load-0001` to `load-10000`, Merchant 5 and Merchant 6 at Accounts on this host and writes their tokens to the new file `F` (mode 600, on Windows with the access list of its folder, so choose a private one; an existing file is refused) for a load run; `load-1000` is the account a run sends over its rate, the others are its customers; `-customers N` signs in only the first N customers (default all 9,999): each sign-in costs Accounts a password hash (64 MiB, on up to half the processors at once; a sign-in that waits more than 2 seconds for one is answered `503 accounts_busy` with `Retry-After: 1`) and tokens live 15 minutes, so sign in only what a run needs (the load script's `CUSTOMERS` must match); a set whose first token expired before the last sign-in is refused and not written.
- It connects from `127.0.0.3`, the address of the demo's API router, which is the only peer whose visitor address built-in protection trusts, with the gateway's client certificate and names a different visitor (`198.18.0.0/15`, the benchmarking range) for each sign-in, so built-in protection counts each one separately; it checks that the CA of the folder issued the server's certificate for the `-accounts` address, or for `-name NAME` when the certificate names another one.

## load

- `load/run.js` is a k6 run of a mix at a constant arrival rate: `MODE=gateway` through the gateway, `local` straight to each API with the caller's token (built-in protection), `direct` straight to each API with identity headers (nothing checked).
- It does not check the certificate of the server, so whoever answers at the address gets the tokens. Run it only on a network of your own, with tokens of the demo accounts.
- Its thresholds always pass: they only name the series that the summary shows. Read `expected` and `dropped_iterations` there before you use a result.
- Tokens come from the file `demo tokens` wrote (`TOKENS`), so sign-in is never timed; a file whose first token expires before the run ends is refused at start; a run started with `k6 run --no-setup` skips that check, so it stops at its first request.
- The n-th request takes the n-th class of a cycle that spreads the classes by share, and the n-th account of a seeded shuffle, so no account's rate depends on chance.
- `WARMUP`, `DURATION` and `STEP` are whole seconds, as `90s`; another form (`1m`) is refused by name.
- `STEPS` (comma-separated rates) with `STEP` (duration) runs a capacity ramp instead of one rate; the header of `run.js` lists every setting.
- Mixes: `mix.json` (`fetch-mix-1`, every class), `poster.json` (signed-in reads and the checkout, which answer the same in every mode) and `security.json` (that mix plus refusals, for modes with checks).
- A mix's shares are percents in steps of 0.25 that sum to 100; another share stops the run before it starts.
- `plan.ts` reads the durations and builds the class cycle for `run.js`; keep it beside `run.js`.
- `stack.json` holds the service ports and account names that `run.js` uses in the `direct` and `local` modes; keep it beside `run.js`.
- `reset` restores every service's seed and clears its receipts.
- `events -dir <state> [-request <id>] [-last N]` prints request events from the gateway's active audit file: every event of the request that `-request` names, or else the last N (`-last` 1 to 10,000, default 20); retained rotated files are not searched. The gateway writes records in batches that each end with an `audit.chain` record. An event is printed only when that record of its run follows; the diagnostics count the events left out. Batches of audit schema 8 and older have no such record, so their events are always printed. The command checks no digest: `apiward audit verify` does.
- `run` takes `-direct` as `up` does: without it the APIs require the gateway's assertion and a state folder lacking `assertion-keys.json` is refused.

## cmd/measure

- `cmd/measure -samples 30 -account cust-001 [-builtin-offset N]` (`-samples` 1 to 50, default 30; `-builtin-offset` -1 to 50,000, default -1 for none) collects preliminary serial wallet latency against an isolated running stack: standalone (Orders called directly), behind APIWard, and with `-builtin-offset` also a `demo up -local` stack started with `EAT_PORT_OFFSET=N`, in rotating order so no condition always goes first. It honors `EAT_PORT_OFFSET`, keeps credentials out of output, checks that every response of every round is the same successful wallet, and emits raw observations and aggregate JSON.

## Other folders

- `internal/services`: the four APIs and Accounts, and every API's operation table (roles, rates, request bodies), which is also the gateway baseline. `internal/guard`: built-in protection. `internal/ports`: the demonstration addresses.
- `client/`: the shop (React and TypeScript, built with Vite) and its browser tests; see `../client/README.md`. `e2e/`: the browser-test helpers shared with APIWard's Dashboard tests. `openapi/`: an OpenAPI description of each API.
