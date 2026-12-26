# The demo tool

`demo up` in detail and the commands that act on a running stack. Back to the [README](../README.md).

## One command

```
go run ./cmd/demo up
```

### Runs and state

- Each run builds the gateway, services, Accounts and both websites from the current sources.
- The website folders `web/admin` and `web/demo` are replaced only when they hold nothing but a website build. A run that finds another file there, or in a `.old` or `.new` folder beside them, stops, names the folder and the file, and changes neither website.
- It prints all fourteen fictional demo accounts; their shared public password is `FetchDemo2026!`.
- The first run asks you to choose a separate password for the Dashboard administrator `root`, then establishes deny-all genesis and confirms the Fetch baseline through the Admin API.
- When the gateway refuses the chosen password (for example a common one), `up` prints the gateway's reason and asks for another password.
- `up -fresh` keeps the earlier deployment aside in `.state.earlier` until the new one has its administrator and policy, then deletes it; when the start ends before that, for example with Ctrl+C at a password prompt, the earlier deployment comes back.
- The folder `.state.failed` keeps the files and logs of a new deployment that `up -fresh` could not complete, until the next such one replaces it (on a gateway host the names are `.gateway.earlier` and `.gateway.failed`). It can hold private keys: every start with a gateway names the folder; delete it when you no longer need the logs.
- Ctrl+C or SIGTERM while `up` or `setup` creates the deployment stops the gateway's install and removes the unfinished folder.
- After a crash during the creation, the next start names the unfinished folder: delete it and start again. After a crash of `up -fresh`, the next `up` brings the earlier deployment back by itself, or finishes the deletion of the earlier one when the new one was complete.
- When only the launcher was killed, the programs that it started keep running: stop them first, because `up` refuses to start while they hold its ports.
- When a folder with the rest of an earlier deployment cannot be deleted, `up` names it with the reason and goes on. The folder can hold private keys; the next start tries again.
- Later runs keep the administrator and policy; service business data starts from its deterministic seed on restart.
- Programs, builds and state are kept in `EAT40005-demo` in the user's data folder: `%LOCALAPPDATA%` on Windows, `~/Library/Application Support` on macOS, `$XDG_DATA_HOME` or `~/.local/share` elsewhere; `-home <dir>` chooses another folder.
- Without a home folder `up` refuses to start; a demonstration in the earlier default (the user cache folder) is named at start, to use with `-home`.
- A later run is refused when `EAT_PORT_OFFSET` differs from the one the deployment was made with.
- When this version's baseline policy differs from the one the deployment started with, `up` says so; the confirmed policy stays as it is.
- Each program's output goes to `<name>.log` in the state folder; a log of 16 MiB or more moves to `<name>.previous.log` at the next start.
- While running, `up` and `run` print every later change of protected admission the gateway logs (for example after an audit log failure).
- A second `up` in the same home folder is refused while the first one builds or runs; one host can still run `-role fetch` and `-role gateway` in one home folder.
- `-fresh` replaces identified earlier state and creates a fresh version 4 deployment; it never migrates a version 3 policy.
- Press Ctrl+C to stop everything.
- `-stdin` also stops when standard input closes, after any password prompts.

### An earlier setup

- `up` refuses a `state/` folder that is not this demonstration's state, such as one left by an earlier setup, before building, and moves or deletes nothing in it.
- An interrupted `up -fresh` can leave `.state.earlier`, `.state.failed` or a `.deleted` folder beside `state/`. The next `up` settles them only when `state/` and each folder it would move or delete is this launcher's: its `demo.json` names this `state/`, or, without a `demo.json`, it holds only files that the launcher and its programs write. Otherwise `up` names the folder, refuses to start and changes nothing.
- A run without a gateway, or with `-role fetch`, refuses in the same way when its run folder, or the `.old` or `.new` folder beside it, is not one a run made.
- `up -fresh` replaces an identified earlier setup after asking for the new password.

### Addresses

- The Dashboard is at `http://127.0.0.1:9440/` and the shop at `http://127.0.0.2:9480/`, through the gateway; `run` serves the shop's files itself on `127.0.0.1:9506`, the website's upstream.
- Metrics are at `http://127.0.0.1:9450/metrics`.
- `EAT_PORT_OFFSET` shifts every port; for example, `1000` selects data port 10480, admin port 10440 and metrics port 10450.

### Services

- At the default offset, Inventory, Orders, Reports, Support and Accounts listen on `127.0.0.1:9501` through `9505`, with protected control listeners on `9601` through `9605`. `e2e/topology.json` lists every address for the browser suites and the gateway's tests.
- Orders reserves Inventory stock, Reports reads Orders history and Support checks a ticket's order at Orders through fixed `/internal/` endpoints, each caller with its own `X-Service-Key`.
- Each run writes new keys `orders.key`, `reports.key` and `support.key` into the state directory; a callee admits only its callers' keys, each at the endpoints that caller uses.
- Those endpoints have no gateway routes.
- Every service response carries `X-Service`; gateway refusals do not.
- The controls expose `/state`, `/receipts` and `/reset` with the bearer secret in `service.secret`, which serves no other purpose.
- Keep the state directory and all service and control listeners private to the local demonstration.

## Demonstration commands

While the stack is running, these commands use its identified `state` directory:

```
go run ./cmd/demo reset -dir <home>/state
go run ./cmd/demo attack -dir <home>/state -scenario flood-search -from 127.0.0.50 -count 65
go run ./cmd/demo attack -dir <home>/state -scenario flood-login -from 127.0.0.51 -count 12
go run ./cmd/demo attack -dir <home>/state -scenario flood-orders -from 127.0.0.52 -count 12
go run ./cmd/demo keys rotate -dir <home>/state
go run ./cmd/demo keys retire -dir <home>/state -kid <old-key-id>
go run ./cmd/demo policy export -dir <home>/state -out <new-policy-file>
go run ./cmd/demo policy stage -dir <home>/state -file <policy-file>
go run ./cmd/demo events -dir <home>/state -last 20
go run ./cmd/demo events -dir <home>/state -request <request-id>
go run ./cmd/demo token -dir <home>/state -subject cust-001
go run ./cmd/demo rebind -dir <home>/state
```

### Attacks

`attack -target https://<gateway-name>:9480 -scenario ... [-ca <folder>/gateway/ca.pem]` sends the same traffic to a gateway on another host from this machine's own address, checking the gateway's certificate against the CA file or the system's roots; it needs no `-dir`.

The order flood signs in as Customer 2 (`cust-002`), keeping Customer 1's (`cust-001`) checkout quota separate. It creates real demonstration cash orders until limited; reset the demo afterwards. Different source addresses isolate the public search and login quotas.

### Keys and policy

- Key and policy commands prompt for the `root` Dashboard password and use its session, Origin and CSRF protections.
- Rotation writes a new pair locally, adds public trust and reloads it before switching Accounts; the old key remains trusted until retirement.
- The current Accounts key cannot be retired; rotation is refused once the gateway trusts 64 keys, its maximum.
- A rotation that stops before it changes the gateway's settings leaves no new key: it deletes the pair itself, or the next `keys` command does, with the temporary files (`.new-<number>.tmp`) that hold one of the two keys.
- A stop in the middle of writing can leave a part of a private key in such a temporary file. Every `keys` command names it: delete it yourself when no demo command runs.
- An interrupted rotation finishes only with the key files that it made. If one is missing or was replaced, put it back and run the command again, or take the new key out of `gateway.json`, run `demo rebind` and rotate again.
- Retiring a key that `keys rotate` made deletes its two files once the reload is confirmed; every other key's files stay on disk.
- The private file goes only when it is the private half of the public file that the gateway trusts. Another file that took its name stays and is named.
- Both delete only files whose SHA-256 digest is in `keys.pending`, the record of an unfinished key change. Another file, or one that changed since, stays and is named: delete it yourself if nothing uses it. The key that Accounts signs with always stays.
- A folder at a key file's name, or a key file that you cannot read or delete, stops the command: move it away and run the command again.
- A `keys.pending` from a version that recorded no digests is still finished if both key files exist, whatever they hold, or dropped, and then its key files stay and are named.
- A `keys.pending` that names a new key in another form than `keys rotate` makes is refused and nothing changes. If `gateway.json` trusts that key and you did not add it, take it out and run `demo rebind`; then delete `keys.pending` and run the command again.
- Two key commands on one state folder never run at once: the second is refused.
- A failed sign-out at the end is reported; the session still ends at the gateway's idle timeout.
- A failed or unconfirmed reload leaves Accounts signing unchanged and reports the uncertainty.
- Policy export writes only to a new file.
- Policy staging validates a complete candidate against the current confirmed revision and does not activate it; it reads at most 4 MiB, and the gateway refuses a policy above its `limits.policy_bytes`.
- No command automatically repeats a write without an answer.
- `reset` tries every service, even after one fails, and names each that failed; it resets Orders, Reports and Support before Inventory and Accounts, so the stock reservations Orders releases at its reset reach Inventory before Inventory restores its seed.
- Commands refuse a state folder whose `gateway.json` or `service.secret` changed since setup or the last key change, naming the file; after changing `gateway.json` by hand, `demo rebind -dir <home>/state` accepts it and prints the old and new digests.
- Commands and `demo events` refuse a state folder that holds a link, whatever its name, and name the entry.
- `-h` on any command prints its flags.

### Data

Money uses integer sen, wallets start at 10000 sen and checkout keys replay the first exact result without repeating the charge or reservation. Business state is in memory.

### Running the stack by hand

To run the stack by hand, build the programs, put APIWard's Dashboard build in `<web-dir>/admin` and the shop build in `<web-dir>/demo`, then:

```
go build -trimpath -o <out-dir>/services.exe ./cmd/services
go build -trimpath -o <out-dir>/accounts.exe ./cmd/accounts
go build -trimpath -o <out-dir>/demo.exe ./cmd/demo
demo setup -dir <new-dir> -web <web-dir> -gateway <apiward-binary>
demo run -dir <new-dir> -web <web-dir> -gateway <apiward-binary> -services <out-dir>/services.exe -accounts <out-dir>/accounts.exe
```

`setup` prints the one-time enrolment secret of the administrator `root`; use both for the first sign-in in the Dashboard.
