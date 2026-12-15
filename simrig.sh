#!/bin/sh
# The Libre rig for the Sport Mode Simulator harness: the harness's rig "libre" (its own Simulator
# pair and slot, ../sportmode-sim/.sims-libre) with this emulator as a third simulated device
# behind the harness's mux, beside its pod and its G7.
#
#   simrig.sh start [-fresh]   the harness's simulators, this emulator, and a mux joining all three
#   simrig.sh stop
#   simrig.sh libre <path> [curl args]   this emulator's HTTP API, e.g. `libre status`, `libre disconnect -X POST`
#   simrig.sh <anything else>  passed to the harness's sim.sh for this rig (apps, install, launch, log, ...)
#
# The apps reach the emulator's stand-in for NFC through LIBRE3SIM_URL, set here for `launch`.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
sm=$(cd "$here/../sportmode-sim" && pwd)
export RIG=libre
. "$sm/.sims-libre"
. "$sm/rig.sh"
out=$sm/build
run=$out/run-libre
LIBRE_SOCK=$rig_tmp/impossible-libre3.sock
LIBRE_API=127.0.0.1:$((8086 + 10 * SLOT))
export SIMCTL_CHILD_LIBRE3SIM_URL=http://$LIBRE_API

libre_running() { pgrep -f "libre3sim-mac .*-api $LIBRE_API" >/dev/null 2>&1; }

case "${1:-}" in
start)
	mkdir -p "$run"
	"$sm/sim.sh" start ${2:-} >/dev/null
	[ -x "$here/libre3sim-mac" ] || go -C "$here" build -o libre3sim-mac .
	fresh=; [ "${2:-}" = -fresh ] || [ ! -f "$run/libre3state.json" ] && fresh="-fresh -age ${LIBRE_AGE:-3h}"
	libre_running || { nohup "$here/libre3sim-mac" -transport impossible -socket "$LIBRE_SOCK" -api "$LIBRE_API" \
		-state "$run/libre3state.json" -keys "$run/libre3sim-keys.json" $fresh >>"$run/libre3.log" 2>&1 </dev/null & }
	sleep 1
	# The harness's mux joins its pod and its G7; start it again with this emulator as a third.
	pkill -f "$out/impossible-mux .*-api $MUX_API( |\$)" 2>/dev/null || true
	sleep 1
	nohup "$out/impossible-mux" -api $MUX_API -socket "$APP_SOCK" -connect-delay "${CONNECT_DELAY:-1500ms}" \
		"$G7_SOCK" "$POD_SOCK" "$LIBRE_SOCK" >"$run/mux.log" 2>&1 </dev/null &
	sleep 1
	"$sm/sim.sh" status
	curl -s -m 3 "http://$LIBRE_API/status" | head -c 400; echo
	;;
stop)
	pkill -f "libre3sim-mac .*-api $LIBRE_API" 2>/dev/null && echo "stopped libre3sim" || true
	"$sm/sim.sh" stop
	;;
libre)
	path=$2; shift 2
	curl -s -m 5 "$@" "http://$LIBRE_API/$path"; echo
	;;
*)
	exec "$sm/sim.sh" "$@"
	;;
esac
