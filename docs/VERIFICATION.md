# Verification plan

Run from the repository root. Go 1.26.3 (per `go.mod`) with network access to the module proxy is assumed; the sandbox that produced this work had neither (see FINDINGS §8), so **steps 1–2 are the first thing to run on your machine**.

## 1. Build and unit tests

```sh
go build ./...
go vet ./...
go test -race -count=1 ./wire ./transport      # protocol, writer, HTTP, CORS, memory bounds
go test -count=1 ./simulator                   # 6 tests fail on the ORIGINAL archive too (FINDINGS §6)
node --test lab_connectors/wire.test.mjs lab_connectors/connectors.test.mjs   # 29 tests
```

Expected: everything passes except the 6 pre-existing `simulator` failures. Any other failure is a regression.
To compare against the original: `git stash` / unzip the original archive and run `go test ./simulator` there; the failing set must be identical.

## 2. Benchmarks

```sh
go test -run xxx -bench . -benchmem -benchtime=2000x ./transport
```

Reports raw/gzip bytes (`raw_B`, `gzip_B`, `B/frame`, `wire_B`), ns/op and allocs/op for telemetry frames, reference datasets (field, thermal, schubnikov) and a `LOAD_CURVE` batch, each in JSON, rounded JSON, text hash and binary.

```sh
go run ./cmd/payloadaudit                      # byte-budget table (markdown), 13 scenarios
go run ./cmd/payloadaudit -fixtures /tmp/fx    # also writes *.v2.bin, *.expected.json, *.legacy.ndjson, ref_*
node lab_connectors/bench/decode_bench.mjs /tmp/fx   # JS decode time, JSON.parse vs v2 vs text hash
```

Regenerate the shipped fixtures: `go run ./cmd/payloadaudit -fixtures lab_connectors/testdata -maxmsgs 30`, then delete the `*.legacy.ndjson` and `ref_{field,thermal,schubnikov}.json` files (keep `ref_*.std.json`).

## 3. Capture real payloads (local server)

```sh
PORT=8000 go run .                                           # new server
# bytes/min as the browser sees them: open the lab in Chrome, DevTools → Network → WS → the socket,
# or measure the server side:
curl -s localhost:8000/statsz
# reference curves
curl -sI -H 'Accept-Encoding: gzip' 'localhost:8000/api/v2/curves/field'                       # X-Wire-Format, ETag
curl -s  -o /dev/null -w '%{http_code} %{size_download}\n' -H 'Accept-Encoding: gzip' 'localhost:8000/api/v2/curves/field?format=json'
curl -s  -o /dev/null -w '%{http_code} %{size_download}\n' 'localhost:8000/api/v2/curves/schubnikov?format=hash&maxPoints=200&mode=lttb'
ETAG=$(curl -sI localhost:8000/api/v2/curves/thermal | awk -F': ' 'tolower($1)=="etag"{print $2}' | tr -d '\r')
curl -s -o /dev/null -w '%{http_code}\n' -H "If-None-Match: $ETAG" localhost:8000/api/v2/curves/thermal   # 304
# legacy client still gets text JSON (no subprotocol):
websocat ws://localhost:8000/ws/thermal | head -3
```

To measure the **old** protocol with the same tooling, run the original archive's `main.go` side by side and compare `/statsz`-equivalent byte counts (the original has no `/statsz`; use DevTools "Transferred" or `websocat | wc -c` for 60 s).

## 4. Render / Vercel smoke test

Backend (Render):
1. Deploy; the log line `wire: …` at start-up shows the effective configuration. The Docker build is unchanged (`go build main.go`, `PORT=8000`).
2. `curl -sI https://<service>/api/v2/curves/field` → `200`, `X-Wire-Format: physlab-bin-2`, `Access-Control-Allow-Origin` only for origins in `ALLOWED_ORIGINS`.
3. `websocat -E --protocol physlab.v2 wss://<service>/ws/field` → binary frames, response header `Sec-WebSocket-Protocol: physlab.v2`; without `--protocol` → JSON text.
4. `curl -s https://<service>/statsz` after a few minutes: `jsonFallbacks` should be 0 (a non-zero value means some value could not be encoded in binary and was sent as JSON text); `idleFramesDropped` is expected to grow while v2 clients sit in IDLE; `binaryConns` / `jsonConns` show which protocol clients negotiated.
5. Rollback switch: set `IDLE_FRAME_DIV=1`, `WS_COMPRESSION=off`, `JSON_SIG_DIGITS=0`; clients that do not offer v2 see the original behaviour.

Frontend (Vercel), per lab (1 `/ws/schubnikov`, 2 `/ws/thermal`, 4 `/ws/field`):
1. Copy `wire.js` and `backendLink.js` next to the app's `store.js`, replace the lab's `useSimulationSocket.js`.
2. In DevTools → Network → WS: request header shows `Sec-WebSocket-Protocol: physlab.v2`, frames are binary, an idle minute transfers a few KB.
3. Sweep, stop, reset, change field/angle/temperature: UI identical to before (charts, phase, progress). Run `LOAD_CURVE` / angle series in lab 4: points appear progressively.
4. Reconnect: kill the Render instance (or toggle offline), the status goes to connecting, backoff attempts show, and the sweep state resumes on return; `online` and tab-visible events retry immediately.
5. Old backend + new frontend (deploy order test): the socket closes once, reconnects at once without the subprotocol and works in JSON mode.
6. CORS: the Vercel origin must be in `ALLOWED_ORIGINS`; check the `Origin`-protected HTTP route from the browser console: `fetch('https://<service>/api/v2/curves/field')`.
