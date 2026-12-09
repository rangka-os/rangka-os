# Third-party components with notice duties

The kernel binary links Go modules under permissive licences (BSD, MIT, Apache-2.0; see `kernel/go.mod`). These need
a word beyond that:

| Module | Licence | Notes |
| --- | --- | --- |
| `github.com/go-sql-driver/mysql` | MPL-2.0 | Used unmodified for MySQL/MariaDB reads (contract 0094). Its source is at https://github.com/go-sql-driver/mysql (the version in `kernel/go.mod`); MPL-2.0 covers those files only. |
| `github.com/eclipse/paho.mqtt.golang` | EPL-2.0 or EDL-1.0 | Used under EDL-1.0 (BSD-3-Clause) for MQTT (contract 0094). |
| `github.com/gorilla/websocket` | BSD-2-Clause | Pulled in by the MQTT client; its WebSocket transport is not used. |

Test-only modules (`github.com/mochi-mqtt/server/v2`, MIT) are not linked into the binary.

This file ships in the release archives and in the image (`/usr/share/doc/rangka/third-party.md`). A generated
notices file with every dependency's licence text (for example with go-licenses) is a follow-up.
