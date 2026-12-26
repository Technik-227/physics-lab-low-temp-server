# Findings: payload audit and byte budget

All numbers are measured in this repository with `go run ./cmd/payloadaudit` (deterministic scenarios driven through the real simulators) and the benchmarks listed in `VERIFICATION.md`. Nothing here is estimated unless it says so.

## 1. Headline

1. **The ~340 MB/transaction figure cannot be reproduced from the code in the archive.** There is no single request that returns hundreds of MB: the only outbound data path is WebSocket JSON (no HTTP/SSE data endpoint, `csv_data/` is not read at runtime). The reference tables are 1.5–10 KB each.
2. What *does* produce hundreds of MB is **sustained rate**: every simulator pushes a full-state JSON frame at 60 Hz (180–620 bytes with long keys and unrounded float64), nothing is compressed (permessage-deflate was never enabled), static curves are resent, and `LOAD_CURVE` emits one JSON message per `MEASUREMENT`. A single idle yprbco tab is 1.52 MB/min ≈ 96 MB/h, so 340 MB is about **3.5 hours of one idle tab**; with several labs open it is much sooner. If the 340 MB number came from Render's egress metrics, that is the mechanism.
3. After the change the same sessions cost **93–99.7 % fewer bytes** (table below), the idle cost drops from 43–96 MB/h to 0.12–1.1 MB/h, and `LOAD_CURVE` goes from 860–3916 messages to 62–68.

## 2. Byte budget (before / after)

Columns: `json` = legacy protocol as shipped; `json+z` = the same with per-message deflate (what simply enabling permessage-deflate would give, no context takeover); `json-r` = legacy with precision clamping (`JSON_SIG_DIGITS=8`); `v2` = physlab.v2 before compression; `v2+z` = physlab.v2 with per-message deflate for messages ≥ 1 KiB (the default).

| scenario | route | msgs (json) | json | json+z | json-r | v2 | v2+z | v2 vs json | JSON MB/h if sustained | v2 MB/h |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| lab4 field: idle 60 s | /ws/field | 3600 | 1.11 MB | 811.1 KB | 1.02 MB | 3.8 KB | 3.8 KB | -99.7% | 69.8 | 0.23 |
| lab4 field: default sweep (100 pts) | /ws/field | 1420 | 476.4 KB | 339.9 KB | 413.3 KB | 19.8 KB | 19.8 KB | -95.9% |  |  |
| lab4 field: LOAD_CURVE 8 angles (dataset grid) | /ws/field | 860 | 174.1 KB | 146.5 KB | 166.1 KB | 9.3 KB | 3.1 KB | -98.2% |  |  |
| lab4 field: LOAD_CURVE 16 angles, stepK 0.25 (worst case) | /ws/field | 3916 | 781.3 KB | 664.0 KB | 724.8 KB | 43.2 KB | 16.2 KB | -97.9% |  |  |
| lab1 schubnikov: idle 60 s | /ws/schubnikov | 1 | 0.3 KB | 0.2 KB | 0.3 KB | 0.5 KB | 0.5 KB | +60% (one-time schema) | 0.0 | 0.03 |
| lab1 schubnikov: full sweep (6 s lower + 100 pts) | /ws/schubnikov | 2163 | 827.9 KB | 590.9 KB | 706.9 KB | 47.0 KB | 47.0 KB | -94.3% |  |  |
| lab2 thermal: idle 60 s | /ws/thermal | 180 | 76.8 KB | 47.8 KB | 73.3 KB | 2.0 KB | 2.0 KB | -97.4% | 4.7 | 0.12 |
| lab2 thermal: GET_CURVE + full sweep | /ws/thermal | 902 | 547.6 KB | 344.6 KB | 453.5 KB | 38.5 KB | 38.5 KB | -93.0% |  |  |
| pressure (hydraulic): idle 60 s | /ws/pressure | 3600 | 704.4 KB | 564.0 KB | 633.5 KB | 6.0 KB | 6.0 KB | -99.1% | 43.3 | 0.37 |
| pressure (hydraulic): sweep 60 s | /ws/pressure | 3600 | 672.1 KB | 531.5 KB | 615.9 KB | 10.8 KB | 10.8 KB | -98.4% | 41.3 | 0.66 |
| yprbco: idle 60 s | /ws/yprbco | 3600 | 1.52 MB | 1.06 MB | 1.27 MB | 17.9 KB | 17.9 KB | -98.9% | 95.9 | 1.10 |
| yprbco: sweep 60 s | /ws/yprbco | 3600 | 1.27 MB | 895.1 KB | 1.15 MB | 22.6 KB | 22.6 KB | -98.3% | 80.0 | 1.39 |
| fluctuation: idle 60 s | /ws/fluctuation | 3600 | 855.1 KB | 661.4 KB | 784.6 KB | 6.1 KB | 6.1 KB | -99.3% | 52.5 | 0.37 |

Reading the table:

- Legacy clients also benefit a little (`json-r`: −8 … −17 %), but the large wins come from v2 (delta frames, quantised floats, columnar batches, idle decimation) which compression alone does not reach (`json+z` is still 340 KB–1 MB for a minute).
- lab_1 (`/ws/schubnikov`) is event-driven and idle-silent (one message), so its idle row is just the one-time schema (+60 % of 300 bytes). Its cost is the sweep: 828 KB → 47 KB.
- lab_4 (`/ws/field`) is the worst case in message count: `LOAD_CURVE` over 16 angles is 3916 JSON messages, 781 KB; v2 sends 68 messages, 16 KB with deflate.
- "MB/h if sustained" is arithmetic (60 s × 60) for idle rows only, not a measured hour.
- Per-dataset reference curves (`/api/v2/curves/*`), raw / gzip bytes: field JSON 9769 / 1383, binary 4304 / 1084; thermal 1572 / 655 vs 996 / 686; schubnikov 6713 / 2575 vs 3644 / 2790. These are tiny and cacheable (ETag/304); the fix for them is to **stop resending**, not to shrink them: axis de-duplication on the socket (a repeated 1204-byte curve costs 12 bytes) and HTTP caching.

## 3. Option A (binary) vs Option B (`y#v#v;x#v…` text)

Benchmarks (`go test -run xxx -bench . -benchmem ./transport`, Go 1.24.7, 2 vCPU sandbox, `-benchtime=2000x`):

| payload | format | raw B | gzip B | ns/op | allocs/op |
|---|---|---:|---:|---:|---:|
| field reference | JSON (encoding/json) | 9769 | 1383 | 84668 | 1 |
| field reference | text hash (Option B, 8 sig. digits) | 9691 | 1383 | 56779 | 0 |
| field reference | binary v2 | 4304 | 1084 | 17856 | 62 |
| thermal reference | JSON | 1572 | 655 | 26189 | 1 |
| thermal reference | text hash | 1562 | 641 | 15847 | 0 |
| thermal reference | binary v2 | 996 | 686 | 7947 | 43 |
| schubnikov reference | JSON | 6713 | 2575 | 74776 | 1 |
| schubnikov reference | text hash | 5856 | 2521 | 45413 | 0 |
| schubnikov reference | binary v2 | 3644 | 2790 | 16975 | 60 |
| telemetry frame, field | JSON / v2 | 354.6 / 14.5 | n/a | 1361 / 242 | 1 / 0 |
| telemetry frame, schubnikov | JSON / v2 | 391 / 22 | n/a | 1459 / 385 | 1 / 0 |
| telemetry frame, thermal | JSON / v2 | 620 / 43 | n/a | 2253 / 456 | 1 / 0 |
| telemetry frame, pressure | JSON / v2 | 197.5 / 7.0 | n/a | 969 / 176 | 1 / 0 |
| `LOAD_CURVE` batch (8 angles) | JSON / v2 | 158921 / 9158 wire B | n/a | 747987 / 143728 | 802 / 99 |

Conclusions:

- Option B saves **≤ 1 % after gzip** over JSON (identical gzip size on field, −2 % on thermal/schubnikov): gzip already removes the repeated keys that the `#` format was designed to avoid. It is faster to produce than `encoding/json` and has zero allocations, but it is also slower to parse in JS than `JSON.parse` (see §5). It is therefore kept only as a compatibility fallback (`format=hash`), not as the primary protocol.
- Binary wins on raw size (−56 % field), but for the small static curves gzip of the binary is **not** smaller than gzip of JSON on schubnikov (2790 vs 2575). The savings that matter are *structural*: delta frames (25–50× per telemetry frame), not resending static data, columnar batches and idle decimation.
- zstd/brotli were not adopted: both require a new module that cannot be added to `go.sum` offline here, and deflate/gzip are stdlib and universally supported by browsers. Compression is configured, not hard-coded (`WS_COMPRESSION`, `WS_COMPRESS_MIN_BYTES`).

Error bounds: see WIRE_PROTOCOL.md §5. All simulator outputs were compared against `encoding/json` of the same struct inside those bounds for every simulator (`transport` tests); JS and Go decoders agree bit-for-bit.

## 4. Algorithmic reductions implemented

| Item | Where | Notes |
|---|---|---|
| LTTB / stride decimation, opt-in full resolution | `wire/lttb.go`, `?maxPoints=&mode=` on `/api/v2/curves/*`, `lttbIndices` in `wire.js` | Server-side so the downsample is applied *before* bytes leave Render. Default is full resolution; Go and JS pick identical indices (tested). It is **not** applied to live sweep points: those are measurements and must never be thinned. |
| Chunked fetch | `?chunk=` (HTTP), `BATCH_CHUNK_ROWS` (WebSocket) | Memory per chunk is constant (~1.2–2.6 KB, ~21 allocs for 512 rows, independent of dataset size). |
| Delta / incremental frames | `wire/encoder.go` frame bitmap | Only changed fields are sent. |
| Axis caching / dedup | per-connection axis table, AXISREF column mode | Repeated x-axes and curves cost a few bytes. |
| Precision clamping with documented bounds | `wire/policy.go` | Q-fixed point or float32 per field; legacy JSON gets significant-digit rounding. |
| Idle decimation | `IDLE_FRAME_DIV` | v2 clients only; see §7. |
| Shared decoder / adapter for lab_1, lab_2, lab_4 | `lab_connectors/wire.js`, `backendLink.js` | One decoder; lab_1 and lab_2 transport code (previously a byte-identical copy except `WS_PATH`) is now one factory. |
| Bounded buffers | `transport/writer.go` | One writer goroutine per connection, retained buffer ≤ 256 KiB, HTTP gzip streamed (no full-size `bytes.Buffer`); tested with a memory-bound test. |

## 5. JS decode time

`node lab_connectors/bench/decode_bench.mjs <full fixture dir>` (Node, mean of 20 runs, whole capture):

## WebSocket streams (decode of the whole capture, ms/run, mean of 20 runs)

| scenario | legacy msgs | v2 msgs | legacy B | v2 B (pre-deflate) | JSON.parse ms | v2 decode ms | v2 columns ms |
|---|---:|---:|---:|---:|---:|---:|---:|
| fluctuation_idle_60_s | 3600 | 3600 | 875655 | 32637 | 3.027 | 2.108 | 1.725 |
| lab1_schubnikov_full_sweep_6_s_lower_100_pts | 2163 | 2163 | 848833 | 48474 | 3.292 | 2.421 | 1.992 |
| lab1_schubnikov_idle_60_s | 1 | 1 | 301 | 481 | 0.001 | 0.021 | 0.026 |
| lab2_thermal_get_curve_full_sweep | 902 | 902 | 560712 | 39445 | 1.434 | 1.707 | 1.218 |
| lab2_thermal_idle_60_s | 180 | 180 | 78660 | 2053 | 0.156 | 0.223 | 0.2 |
| lab4_field_default_sweep_100_pts | 1420 | 1420 | 487820 | 20730 | 1.079 | 0.655 | 0.58 |
| lab4_field_idle_60_s | 3600 | 3600 | 1164086 | 18280 | 2.576 | 1.361 | 1.374 |
| lab4_field_load_curve_16_angles_stepk_0_25_worst_case | 3916 | 68 | 800091 | 44458 | 1.931 | 1.225 | 0.216 |
| lab4_field_load_curve_8_angles_dataset_grid | 860 | 62 | 178307 | 9738 | 0.596 | 0.226 | 0.085 |
| pressure_hydraulic_idle_60_s | 3600 | 3600 | 721359 | 32589 | 1.711 | 1.354 | 1.659 |
| pressure_hydraulic_sweep_60_s | 3600 | 3600 | 688187 | 21963 | 3.111 | 1.528 | 1.127 |
| yprbco_idle_60_s | 3600 | 3600 | 1598452 | 104726 | 3.733 | 2.95 | 2.18 |
| yprbco_sweep_60_s | 3600 | 3600 | 1333650 | 37161 | 3.453 | 2.115 | 1.923 |

## Reference datasets (one HTTP body, ms/run)

| lab | JSON B | hash B | bin B | JSON.parse ms | parseSeriesHash ms | decodeRecords ms |
|---|---:|---:|---:|---:|---:|---:|
| field | 9769 | 9691 | 4312 | 0.0351 | 0.0863 | 0.0065 |
| thermal | 1572 | 1562 | 1008 | 0.0082 | 0.0210 | 0.0033 |
| schubnikov | 6713 | 5856 | 3656 | 0.0293 | 0.0699 | 0.0060 |

v2 decoding (pure JS) is faster than `JSON.parse` of the legacy stream in most scenarios (up to 2.6× on batches) and slower on small, low-message-count captures by a fraction of a millisecond (thermal idle: 0.22 vs 0.16 ms for 180 messages). In `columns` mode a 62–68-message `LOAD_CURVE` capture decodes 7–9× faster than the legacy stream (0.085 vs 0.596 ms, 0.216 vs 1.931 ms). For the reference sets the text hash is ~2.5× slower than `JSON.parse`, and the binary decoder is 2.5–5× faster. Absolute numbers are small (≈ 0.02–0.05 ms per second of 60 Hz telemetry) and were measured on Node, not in a browser.

## 6. Do the `simulator/*_test.go` invariants change?

No physics file was edited. `simulator/reference.go` is new and read-only (copies of the existing tables).
`go test ./simulator` fails **6 tests, identically on the untouched archive and on the reworked tree**: `TestFieldLoadCurveEmitsDistinctCurvePerAngle`, `TestFieldLoadCurveDefaultsToLiveConditionsAndSweepWindow`, `TestFieldSweepsAtDifferentAnglesKeepTheirAngleAndDiffer`, `TestFieldParameterClamping`, `TestSchNormalizeField`, `TestSchCommandsKeepFieldInRange` (for example the test expects `schNormalizeField(99) == 15`, the code returns 14). The tests are out of sync with the solvers. I did not change the physics or the fixtures to hide this; it needs an owner's decision on which side is right.

## 7. Behaviour changes to be aware of

1. **Idle decimation (v2 clients only, default on).** While `phase == "IDLE"` one frame in 6 is sent (60 Hz → 10 Hz). A command issued in IDLE can therefore be reflected up to ~100 ms later. Lab_1/lab_2 frames are envelopes and are not decimated; only lab_4 and the other direct-frame routes are. Set `IDLE_FRAME_DIV=1` to disable. Legacy clients are unaffected.
2. **Quantisation of v2 floats** (bounds in WIRE_PROTOCOL.md §5). Legacy JSON clients receive 8 significant digits instead of full float64 unless `JSON_SIG_DIGITS=0`.
3. Subprotocol negotiation, `X-Wire-Format` header, new routes `/api/v2/curves/*` and `/statsz`. Existing routes, CORS and origin check are unchanged.
4. Frontend: binary decode and automatic fallback to JSON (see WIRE_PROTOCOL.md §1).

## 8. Assumptions and what was not verified

- `gorilla/websocket` and the Go 1.26.3 toolchain could not be downloaded (the module proxy is blocked in the sandbox). Tests ran on Go 1.24.7 with `-modfile` and stdlib only; `main.go` was compile-checked against a hand-written stub of the gorilla API (not shipped). **`main.go` has not been compiled against the real library**: run `go build ./... && go test -race ./...` on your machine first. The code only uses `Upgrader.Subprotocols`, `EnableCompression`, `websocket.Subprotocols(r)`, `Conn.EnableWriteCompression/SetCompressionLevel/WriteMessage/SetWriteDeadline` which exist in v1.5.3.
- Render and Vercel were not exercised. `../store` and `../constants` (the lab apps' own modules) are not in the archive; the connectors were tested against stubs of them. `wire.js` and `backendLink.js` must be copied next to `store.js` in each lab app (the connector files import `../wire` and `../backendLink`).
- `useSimStore` / `useLabStore` method names (`applyServerFrame`, `addMeasurements`, …) are used exactly as in the originals.
- The 340 MB origin is unknown (see §1). Capture a real session with the commands in VERIFICATION.md §3 to confirm which route dominates.
- `usePhysicsEngine.js` in lab_1/lab_2 is a local (no network) engine and lab_4's is a no-op; they carry no transport cost and were left byte-identical.
- Browser-level behaviour (the handshake refusal fallback, `binaryType`) was tested with a mock WebSocket, not in a real browser.
- Dockerfile is unchanged: `go build main.go` still works because `main.go` is the only `main`-package file in the root and imports the new packages by module path.
