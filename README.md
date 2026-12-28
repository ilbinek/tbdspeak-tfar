# TFAR for TBDSpeak

The [TBDSpeak](https://tbdspeak.com) plugin for
[Task Force Arrowhead Radio](https://github.com/michail-nikolaev/task-force-arma-3-radio)
in Arma 3. It does what TFAR's TeamSpeak plugin does; the addon is the same for both.

TBDSpeak comes with it. This is the source.

```
Arma ─ TBDSpeak's extension DLL ─ WebSocket on this computer ─ this plugin ─ TBDSpeak
```

The DLL takes the place of `task_force_radio_pipe_x64.dll`, passes every string on as it
is, and is part of TBDSpeak.

## Build

With [Go](https://go.dev/dl/) 1.27:

```sh
go test ./...
go run github.com/ilbinek/tbdspeak-plugin-kit/cmd/tbdplugin build   # main.wasm
go run github.com/ilbinek/tbdspeak-plugin-kit/cmd/tbdplugin pack    # tfar-<version>.tbdplugin
```

To try it, load this folder in **Settings › Plugins**. TBDSpeak loads every new build by
itself, also during a mission. How plugins work is in the
[plugin kit](https://github.com/ilbinek/tbdspeak-plugin-kit).

## When TFAR changes

| In TFAR's `ts/src` | Here |
|---|---|
| commands from the game (`POS`, `FREQ`, …) | `internal/tfar/session.go`, for 0.9.x `legacy.go` |
| players, radios and speakers | `internal/tfar/build.go` |
| who hears whom: distance, walls, vehicles | `internal/gamevoice/reach.go`, `intercom.go` |
| radio range, antennas, terrain | `internal/gamevoice/radio.go` |
| volumes, microphone, channel, name | `internal/gamekit` |

An unknown command is ignored. Keep old forms of a command working: servers update late.
A test with the string the addon sends goes into `internal/tfar/session_test.go`.

## Licence

[APL-SA](LICENSE.md), like TFAR, whose behaviour this follows and partly takes over.
Published with the permission of TFAR's authors.
