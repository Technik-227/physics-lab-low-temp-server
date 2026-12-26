# physics-lab-low-temp-server

## Wire protocol (physlab.v2)

Telemetry is sent as a compact binary protocol to clients that offer the `physlab.v2` WebSocket subprotocol; other clients still receive the original JSON. See `docs/FINDINGS.md` (audit and byte budget), `docs/WIRE_PROTOCOL.md` (spec, env vars) and `docs/VERIFICATION.md` (commands and smoke tests).
Frontend: copy `lab_connectors/wire.js` and `lab_connectors/backendLink.js` next to each lab app's `store.js`.
