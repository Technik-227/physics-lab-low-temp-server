# physlab.v2 wire protocol

Status: version 2 (`physlab.v2`). Legacy JSON text (v1) is still served to clients that do not offer v2.
Reference implementations: Go encoder/decoder `wire/`, JS decoder `lab_connectors/wire.js`. The two decoders are tested bit-for-bit against each other on 13 recorded scenarios.

## 1. Negotiation

| Item | Value |
|---|---|
| WebSocket subprotocol | `physlab.v2` (`wire.Subprotocol`) |
| Upgrade response header | `X-Wire-Format: physlab-bin-2` (v2) or `json-1` (legacy) |
| v2 frames | WebSocket **binary** messages |
| Legacy frames | WebSocket **text** messages, same JSON shape and key order as before |
| HTTP media types | `application/vnd.physlab.v2+binary`, `text/vnd.physlab.series-hash` |

A client that offers no subprotocol gets legacy JSON, so old frontends keep working against a new server.
A new frontend against an **old** server: browsers abort a handshake when a subprotocol was offered and none was selected. `backendLink.js` (`createNegotiator`) detects "closed without ever opening", flips to legacy mode for the page lifetime and reconnects immediately without the subprotocol. No backoff slot is consumed.

Per-connection state (schemas, previous values, string table, axis table) exists on both ends and is discarded on close. A decode error therefore means the state is lost; clients close the socket and reconnect in legacy mode.

## 2. Message envelope

Every wire message starts with one byte `0x20 | kind`. High nibble 2 is the protocol version. One WebSocket message may carry several wire messages back to back (e.g. a schema followed by the first frame).

| kind | name | body |
|---|---|---|
| 1 | schema | `uvar id, str name, uvar n, n × (str fieldName, u8 kind, u8 enc, u8 decimals [, uvar childSchemaId if kind=6])` |
| 2 | frame | `uvar schemaId, bitmap[(n+7)/8], changed fields…` |
| 3 | batch | `uvar schemaId, uvar part, uvar parts, uvar rows, one column per field` |
| 4 | envelope | `strref type, strref payloadKey, 0x22, frame` → `{type, [payloadKey]: frame}` |

Integers: `uvar` = LEB128, `zig` = zigzag varint, floats little endian. `strref` = `uvar 0` followed by `uvar len, bytes` (defines a new table entry) or `uvar k` (reference to entry `k-1`). The string table is per connection and shared by schemas, frames and columns.

Field kinds: 1 bool, 2 int, 3 float, 4 nullable float (`*float64`, JSON `null`), 5 string, 6 array of struct (columnar), 7 array of float (columnar). Schemas are derived by reflection from the Go DTO `json` tags and sent **once per connection** before first use, so adding a DTO field needs no JS change.

Field encodings (`enc`): 0 F32 (binary32, relative error ≤ 2⁻²⁴ ≈ 6.0e-8), 1 Q (fixed point, `decimals` decimals, absolute error ≤ 0.5·10⁻ᵈ), 2 F64 (lossless).

## 3. Frames (delta)

The bitmap has one bit per schema field, LSB first. Set bit = the value changed since the last frame of this schema; its new value follows in field order.

- bool: 1 byte; int: zigzag delta; string: `strref`.
- float Q: zigzag delta of the quantised integer; F32: 4 bytes; F64: 8 bytes.
- nullable float: presence byte, then the number.
- array fields (6, 7) are included only if their bit is set and are always sent whole: `uvar n` then a column.
- Unset bit = value unchanged. The decoder returns the full object each time, with the same keys as the legacy JSON.

Steady-state telemetry (only a few fields changing) is 7–43 bytes/frame versus 180–620 bytes of JSON.

## 4. Columns (arrays, batches)

Each column starts with a mode byte.

| mode | name | payload |
|---|---|---|
| 0 | CONST | one value |
| 1 | LININT | `zig q0, zig step` (value i = q0 + i·step) |
| 2 | LINF | `zig q0, f64 step` (uniform grid, rounded to the quantum) |
| 3 | DELTA | `zig q0, zig d1, zig d2…` |
| 4 | RAW32 | align 4, `n × f32` |
| 5 | AXISREF | `uvar k`: copy of the k-th remembered column (must have length n) |
| 6 | BITS | bool bitset |
| 7 | DICT | `n × strref` |
| 8 | RAW64 | align 8, `n × f64` |

Alignment is relative to the **start of the WebSocket message**, so JS can build zero-copy `Float32Array`/`Float64Array` views over the received buffer (`decode(data, {columns:true})`).

Axis table: every non-const float column with 8 ≤ n ≤ 65536 is appended to a per-connection table (max 64 entries, both sides apply the same rule). A later identical column (e.g. the same field grid or temperature axis resent with every curve) is sent as AXISREF, a few bytes instead of the whole array.

Batches carry a columnar block of rows (used for LOAD_CURVE `MEASUREMENT` events). A burst is chunked to ≤ `BATCH_CHUNK_ROWS` rows (default 512) and `part/parts` order the chunks; the encoder never holds more than one chunk in memory. The JS decoder flattens a batch back into row objects shaped like the legacy `MEASUREMENT` messages, or returns `{kind:"batch", columns}` with typed arrays when `columns:true`.

## 5. Precision policy and error bounds

Default policy (`wire/policy.go`, one place to change):

| class | fields | encoding | bound |
|---|---|---|---|
| fixed point, 4 decimals | temperatureK, targetTemperatureK, criticalTempK, criticalTempDerivativeK, upperSaddleTempK, x, lowerProgress, cooldownProgress | Q4 | ≤ 5e-5 abs |
| fixed point, 3 decimals | timeS, timestamp, fieldOe, fieldH, angleDeg, pressureKbar | Q3 | ≤ 5e-4 abs |
| fixed point, 5 decimals | solenoidCurrentA | Q5 | ≤ 5e-6 abs |
| everything else (float) | | F32 | ≤ 6e-8 rel |
| any field | | F64 | 0 |

Values that are NaN/±Inf/out of fixed-point range are never silently clamped: scalars are sent as 0 and counted in `Encoder.Stats.Sanitized`; columns fall back to RAW64.
Legacy JSON clients get significant-digit clamping (`JSON_SIG_DIGITS`, default 8, relative error ≤ 5e-8, `0` = exact `encoding/json`); NaN/Inf become `null`.
Physics is not touched: rounding happens in the DTO→wire adapter only, after the solver step.

## 6. Reference-curve HTTP endpoint

`GET /api/v2/curves/{field|thermal|schubnikov}` (static, read-only copies of the existing tables from `simulator.Reference`).

| query | values |
|---|---|
| `format` | `bin` (default, records), `hash` (Option B text), `json` |
| `maxPoints` | N ≥ 3: server-side LTTB (or stride) downsampling; omit/0 = full resolution |
| `mode` | `lttb` (default) or `stride` |
| `sig` | significant digits for `hash`/`json` (default 8) |
| `chunk` | rows per record for `bin` |

Responses: `Content-Type` as above, `X-Wire-Format`, `ETag` + `If-None-Match` → `304`, `Content-Encoding: gzip` when the client sends `Accept-Encoding: gzip` (streamed straight into the response writer, no full-size buffer), CORS identical to the WebSocket origin check.
Binary body = records `u32 len | u32 0 | payload | pad to 8`, decoded by `decodeRecords`.

Option B text format: `PL1;name#v#v#…;name#v…`, empty value = NaN. It is a compatibility fallback only (see FINDINGS §3).

## 7. Server behaviour and configuration

| Variable | Default | Effect |
|---|---|---|
| `WS_COMPRESSION` | on | `off` disables permessage-deflate negotiation |
| `WS_COMPRESS_MIN_BYTES` | 1024 | messages below this are never compressed (0 = never compress) |
| `IDLE_FRAME_DIV` | 6 | v2 clients only: while `phase=="IDLE"` send every Nth frame; 1 = off |
| `BATCH_CHUNK_ROWS` | 512 | max rows per batch chunk |
| `JSON_SIG_DIGITS` | 8 | legacy JSON precision; 0 = exact |
| `ALLOWED_ORIGINS` | (unchanged) | origin allow-list, now shared by WebSocket and HTTP CORS |
| `PORT` | 8000 (Dockerfile) | unchanged |

- Writes are done by one goroutine per connection with a retained buffer capped at 256 KiB; larger messages use a temporary buffer that is released after the write.
- If a value cannot be encoded (`ErrUnsupported`), the message is sent as legacy JSON text and the `jsonFallbacks` counter is incremented; the decoders accept text and binary on the same socket.
- `GET /statsz` returns cumulative counters as JSON: `messages`, `bytes`, `idleFramesDropped`, `jsonFallbacks`, `batches`, `batchedRows`, `binaryConns`, `jsonConns`. It exposes no per-client data.

## 8. Versioning

The version is in the high nibble of every message byte and in the subprotocol name. Adding fields to a DTO is compatible (schemas are in-band). Changing a field's meaning, a column mode or the header layout requires `physlab.v3`; servers may offer several subprotocols in preference order.
