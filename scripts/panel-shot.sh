#!/bin/sh
# Render the Tasks panel (mod/docket) in a throwaway herdr-app and save a PNG.
# Own app home, own herdr-core, own docket database: the live ~/.config/herdr-app,
# its spaces and ~/.local/share/docket are never touched. A second window opens
# on screen for a few seconds.
#   scripts/panel-shot.sh [out.png] [--live]
#   scripts/panel-shot.sh before.png after.png   # a before/after pair: the before run uses the
#                                                 # pristine binary (PS_SHIM=none), the after run the
#                                                 # fixture shim (PS_SHIM=fixture); each run prints its mode
#   --live: panel reads a COPY of your task list (default: fixture tasks)
#   PS_SHIM=fixture|none: inject source/bench_of into `ls --json` (default fixture; --live is always
#     none), so a pair never shows a visual change the before run faked.
#   PS_STATE=on|all|nofolder|fail|proof|prefs|reviewidle: autopilot on / scope All / space without folder /
#     docket failing / a ready task open, its shape and its proof with an image / the settings screen, the
#     worker's model dropdown open and its Models disclosure open (the catalog read from the seeded cache in
#     fixture mode) / a review task the watchdog flagged idle, for a before/after pair of the needs-you surface;
#   PS_BUILD_ROOT=DIR: build the docket binary from DIR instead of this repo (a before run on the base
#     commit, the after run on the branch: same screen, same fixture, only the binary differs)
#     PS_PREFS_DROPDOWN=0 keeps the dropdown closed (more of the catalog on screen), PS_PREFS_AGENT=pi
#     sets another worker agent (its Models disclosure shows the no-provider hint)
#   The fixture "replay from an automation" task carries source and bench_of (a DOCKET_BIN
#   shim adds them to `ls --json`: fixtures are plain adds, never a real `docket replay`), so its badges render.
#   In fixture mode the shim also gives claude a provider and price tiers in `agents --json`, and a fresh
#   models.dev cache is seeded at $T/models.json from internal/catalog/testdata/api.json, so
#   `docket models --agent claude --json` answers cache-first and `docket agents --json` derives tiers;
#   DOCKET_MODELS_URL points at a closed port, so a fetch (a before run's missing cache) fails at once
#   instead of reaching models.dev. --live copies the real cache next to the copied database instead.
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
# portable in-place edit: GNU sed takes -i alone, BSD wants -i ''
sedi() { if sed --version >/dev/null 2>&1; then sed -i "$@"; else sed -i '' "$@"; fi; }
out=.docket/panel.png; live=0; first=""; second=""
for a in "$@"; do case $a in --live) live=1 ;; --*) ;; *) if [ -z "$first" ]; then first=$a; else second=$a; fi ;; esac; done
if [ -n "$second" ]; then # two outputs = a before/after pair: before pristine, after with the shim
	aftershim=fixture
	liveflag= # $liveflag word-splits to nothing or to --live ("0" is not null, so not ${live:+--live})
	if [ "$live" = 1 ]; then liveflag=--live; aftershim=none; fi # --live is never injected
	echo "panel-shot: pair mode: before=$first shim=none, after=$second shim=$aftershim"
	PS_SHIM=none sh "$0" "$first" $liveflag
	PS_SHIM=$aftershim sh "$0" "$second" $liveflag
	exit 0
fi
if [ -n "$first" ]; then out=$first; fi
case $out in /*) ;; *) out=$PWD/$out ;; esac
mkdir -p "$(dirname "$out")"

T=$(mktemp -d /tmp/ps.XXXXXX)
cleanup() {
	pid=$(lsof -t "$T/herdr-app.sock" 2>/dev/null | head -1 || true)
	[ -n "$pid" ] && kill "$pid" 2>/dev/null || true
	# no lsof (Linux): find the app by its home in /proc/*/environ
	for p in /proc/[0-9]*; do
		[ -r "$p/environ" ] || continue
		if ( tr '\0' '\n' <"$p/environ" ) 2>/dev/null | grep -q "^HERDR_APP_HOME=$T\$"; then kill "${p#/proc/}" 2>/dev/null; fi
	done
	sleep 2
	# the isolated core: its holder carries our state dir, its launcher is the parent
	for h in $(pgrep -f "$T/state" 2>/dev/null; pgrep -f "$T/run" 2>/dev/null); do
		kill "$(ps -o ppid= -p "$h" | tr -d ' ')" "$h" 2>/dev/null || true
	done
	rm -rf "$T" 2>/dev/null || { sleep 3; rm -rf "$T" 2>/dev/null || true; }
}
trap cleanup EXIT
trap "exit 130" INT TERM

mkdir -p "$T/mods" "$T/layouts" "$T/state" "$T/data" "$T/run"
chmod 700 "$T/run"
for m in docket docket-artifacts docket-graph docket-tabs; do [ -d "$root/mod/$m" ] && ln -s "$root/mod/$m" "$T/mods/$m"; done
if [ "${PS_STATE:-}" = all ]; then # no click command: start the copy of the mod on scope All
	rm "$T/mods/docket"; cp -R "$root/mod/docket" "$T/mods/docket"
	sedi 's/this.scope = "space"; *\/\/ "space"/this.scope = "all"; \/\/ "space"/' "$T/mods/docket/main.js"
	grep -q 'this.scope = "all"; //' "$T/mods/docket/main.js" || { echo "panel-shot: PS_STATE=all patch failed" >&2; exit 1; }
fi
# the layout minus the Automations tab: that mod isn't in a throwaway home
jq 'walk(if type=="array" then map(select((type=="object" and (.id=="automations" or .content.mod=="automations"))|not)) else . end)' \
	"$root/layouts/docket.json" > "$T/layouts/docket.json"
# skip the welcome tour; show the docket layout
printf '{"frame.welcomed":"finished","layout":"docket"}\n' > "$T/shared.json"

# no "Updated to" toast over the panel
printf '{"last_run":"%s","presented":[]}\n' "$(herdr-app --version | grep -o '[0-9][0-9.]*' | head -1)" > "$T/update-notes.json"

# the panel and the fixtures run THIS worktree's docket, not the installed one
# (PS_BUILD_ROOT points the build at another checkout for a before/after pair)
mkdir "$T/bin"; (cd "${PS_BUILD_ROOT:-$root}" && go build -o "$T/bin/docket" ./cmd/docket)
export DOCKET_BIN=$T/bin/docket PATH=$T/bin:$PATH

# a git repo for the space's folder
mkdir "$T/repo"; repo=$(cd "$T/repo" && pwd -P)
git -C "$repo" init -q -b main
git -C "$repo" -c user.name=t -c user.email=t@t commit -q --allow-empty -m init

export DOCKET_DB=$T/tasks.db DOCKET_CONFIG=$T/config.toml
shim=${PS_SHIM:-fixture}
if [ "$live" = 1 ]; then # --live reads a copy of the real list: never injected
	shim=none
	src=${DOCKET_LIVE_DB:-$HOME/.local/share/docket/tasks.db}
	sqlite3 "file:$src?mode=ro" ".backup '$DOCKET_DB'"
	# the real catalog cache next to the copied database, so --live renders it too
	[ -f "$HOME/.local/share/docket/models.json" ] && cp "$HOME/.local/share/docket/models.json" "$T/models.json" || true
else
	: > "$DOCKET_CONFIG"
	# keep the throwaway offline: a fetch (a before run's missing cache) fails at once
	export DOCKET_MODELS_URL=http://127.0.0.1:1/
	(cd "$repo" &&
	 docket add "Fixture: a task waiting to start" --prompt "x" >/dev/null &&
	 docket add "Fixture: another idea" --prompt "x" >/dev/null &&
	 docket add "Fixture: a replay from an automation" --prompt "x" --agent claude --model opus >/dev/null &&
	 docket add "Fixture: a third one, dropped" --prompt "x" >/dev/null &&
	 docket cancel "$(docket ls --json | sed -n 's/.*"id": *"\([^"]*\)".*/\1/p' | tail -1)" >/dev/null)
	# The replay fixture carries source and bench_of (the CLI writes bench_of on a real
	# replay, but fixtures are plain adds): a thin shim on DOCKET_BIN adds them to
	# `ls --json`, and gives claude a provider and price tiers in `agents --json`, so the
	# panel's badges, provider label and tier labels render. The model catalog itself
	# comes from the seeded cache ($T/models.json, written just below): `docket models
	# --agent claude --json` answers cache-first from it.
	# Exported only in shim mode fixture (default; the after run of a pair): a before run
	# (PS_SHIM=none) keeps the pristine binary, so the pair can actually differ.
	if [ "$shim" = fixture ]; then # seed a fresh cache from the repo's own api.json fixture
		jq -n --slurpfile api "$root/internal/catalog/testdata/api.json" \
			'{fetched_at: (now | todate), source: "https://models.dev/api.json", api: $api[0]}' > "$T/models.json"
	fi
	cat > "$T/bin/docket-shot" <<EOF
#!/bin/sh
real="$T/bin/docket"
if [ "\$1" = ls ]; then
	tmp=\$(mktemp)
	"\$real" "\$@" >"\$tmp"; code=\$?
	if [ \$code -eq 0 ]; then
		jq --arg t "Fixture: a replay from an automation" \
			'. as \$all | map(if .title == \$t then . + {source: "automation:nightly-bench/42", bench_of: (\$all | map(.id) | first)} else . end)' "\$tmp"
	else
		cat "\$tmp" >&2
	fi
	rm -f "\$tmp"; exit \$code
fi
if [ "\$1" = agents ]; then
	tmp=\$(mktemp)
	"\$real" "\$@" >"\$tmp"; code=\$?
	if [ \$code -eq 0 ]; then
		jq 'def add: if .name == "claude" then . + {provider: "anthropic", tiers: {opus: "premium, \$20/MTok", sonnet: "premium, \$15/MTok", haiku: "standard, \$5/MTok", fable: "standard, \$5/MTok"}} else . end;
		    if type == "object" and has("agents") then .agents |= map(add) else map(add) end' "\$tmp"
	else
		cat "\$tmp" >&2
	fi
	rm -f "\$tmp"; exit \$code
fi
exec "\$real" "\$@"
EOF
	chmod +x "$T/bin/docket-shot"
	if [ "$shim" = fixture ]; then export DOCKET_BIN=$T/bin/docket-shot; fi # none: the pristine binary
fi
case $shim in
	fixture) echo "panel-shot: shim mode fixture: DOCKET_BIN=$DOCKET_BIN injects source/bench_of into ls --json and provider+tiers into agents --json; catalog cache seeded at $T/models.json, shot $out" ;;
	none) echo "panel-shot: shim mode none: DOCKET_BIN=$DOCKET_BIN is the pristine binary, no catalog cache, shot $out" ;;
esac

if [ "${PS_STATE:-}" = proof ]; then # a ready task whose proof.md shows a screenshot by relative path
	mkdir "$T/proof"
	python3 -I - "$T/proof" <<'PY'
import struct, sys, zlib
w, h = 320, 160
def png(path, f):
    raw = b"".join(b"\0" + bytes(v for x in range(w) for v in f(x, y)) for y in range(h))
    chunk = lambda t, d: struct.pack(">I", len(d)) + t + d + struct.pack(">I", zlib.crc32(t + d) & 0xFFFFFFFF)
    open(path, "wb").write(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b""))
png(sys.argv[1] + "/before.png", lambda x, y: (200, y * 255 // h, 120))
png(sys.argv[1] + "/after.png", lambda x, y: (x * 255 // w, y * 255 // h, 160))
PY
	printf 'Fixture: the screen, before and after.\n\n## Before / After\n\n**Before**\n\n![Before](before.png)\n\n**After**\n\n![After](after.png)\n\n## Not proven\n- nothing\n' > "$T/proof/proof.md"
	printf 'The new call path.\n\n```diff\n accept\n-  worktree remove\n+  dropWorktree\n+    stopProcesses\n+    clearDir\n```\n' > "$T/proof/shape.md"
	(cd "$repo" && docket add "Fixture: ready with a screenshot" --prompt "x" >/dev/null)
	rid=$(cd "$repo" && docket ls --json | jq -r '.[]|select(.title|test("ready with a screenshot"))|.id')
	sqlite3 "$DOCKET_DB" "update tasks set data = json_set(data, '$.state', 'ready', '$.proof', '$T/proof/proof.md') where id = '$rid'"
	# no click command: the copy of the mod starts with that task open
	rm "$T/mods/docket"; cp -R "$root/mod/docket" "$T/mods/docket"
	sedi "s|this.open = null; *// id of|this.open = { id: \"$rid\", machine: \"\" }; // id of|" "$T/mods/docket/main.js"
	grep -q "this.open = { id: \"$rid\"" "$T/mods/docket/main.js" || { echo "panel-shot: PS_STATE=proof patch failed" >&2; exit 1; }
fi

if [ "${PS_STATE:-}" = reviewidle ]; then # a review task the watchdog flagged idle: the panel shows its needs-you surface ("Worker idle") where the base binary shows "In review"
	(cd "$repo" && docket add "Fixture: a review flagged idle" --prompt "x" >/dev/null)
	rid=$(cd "$repo" && docket ls --json | jq -r '.[]|select(.title|test("flagged idle"))|.id')
	sqlite3 "$DOCKET_DB" "update tasks set data = json_set(data, '$.state', 'review', '$.idle', json('true'), '$.status', 'in review, round 1', '$.round', 1) where id = '$rid'"
fi

if [ "${PS_STATE:-}" = prefs ]; then # the settings screen: worker's model dropdown open (tier labels, unless PS_PREFS_DROPDOWN=0), its Models disclosure open (catalog from the seeded cache)
	[ -n "${PS_PREFS_AGENT:-}" ] && (cd "$repo" && docket settings set worker.agent "$PS_PREFS_AGENT" --everywhere >/dev/null)
	rm "$T/mods/docket"; cp -R "$root/mod/docket" "$T/mods/docket"
	sedi "s|this.prefs = null; *// the settings view, when open|this.prefs = { scope: \"everywhere\", repo: \"\", machine: \"\", rows: null, inputs: {} }; this.loadAgents(cx, \"\"); this.loadPrefs(cx); // the settings view, when open|" "$T/mods/docket/main.js"
	repl='this.modelsOpen = { worker: true }; this.loadCatalog(cx, "claude");'
	if [ "${PS_PREFS_DROPDOWN:-1}" = 1 ]; then repl="this.dropdown = \"dk-sel-worker.model\"; $repl"; fi
	sedi "s|this.dropdown = null;|$repl|" "$T/mods/docket/main.js"
	grep -q 'this.loadCatalog(cx, "claude");' "$T/mods/docket/main.js" || { echo "panel-shot: PS_STATE=prefs catalog patch failed" >&2; exit 1; }
	if [ "${PS_PREFS_DROPDOWN:-1}" = 1 ]; then
		grep -q 'this.dropdown = "dk-sel-worker.model";' "$T/mods/docket/main.js" || { echo "panel-shot: PS_STATE=prefs dropdown patch failed" >&2; exit 1; }
	fi
fi
export HERDR_APP_HOME=$T XDG_STATE_HOME=$T/state XDG_DATA_HOME=$T/data HERDR_TELEMETRY=0 HERDR_APP_NO_SOUND=1
# Linux: the core's socket lives in XDG_RUNTIME_DIR, so isolate that too (with
# the session's wayland/dbus sockets linked in), else the throwaway app attaches
# to the running core and its machines. Also drop this shell's core pointers.
if [ -n "${XDG_RUNTIME_DIR:-}" ]; then
	for s in wayland-0 bus dconf pulse pipewire-0 at-spi; do ln -s "$XDG_RUNTIME_DIR/$s" "$T/run/$s" 2>/dev/null; done
fi
export XDG_RUNTIME_DIR=$T/run
unset HC_SCOPE HC_TERMINAL_SOCKET HC_TERMINAL_ID
[ "${PS_STATE:-}" = on ] && (cd "$repo" && docket autopilot on --repo "$repo" >/dev/null)
if [ "${PS_STATE:-}" = fail ]; then # the panel's docket exits 1 on autopilot, like a broken install
	printf '#!/bin/sh\n[ "$1" = autopilot ] && { echo "boom: config.toml: bad value" >&2; exit 1; }\nexec %s "$@"\n' "$DOCKET_BIN" > "$T/bin/docket-panel"
	chmod +x "$T/bin/docket-panel"; export DOCKET_BIN=$T/bin/docket-panel
fi
herdr-app >"$T/app.log" 2>&1 &
i=0
until herdr-app status >/dev/null 2>&1; do
	i=$((i+1)); [ $i -gt 40 ] && { echo "panel-shot: herdr-app did not start" >&2; cat "$T/app.log" >&2; exit 1; }
	sleep 0.5
done
herdr-app check "$root/mod/docket" >/dev/null
if [ "${PS_STATE:-}" = nofolder ]; then herdr-app do space.new --name shot --folder "" >/dev/null
else herdr-app do space.new --name shot --folder "$repo" >/dev/null; fi
sleep 7   # first refresh of the panel
herdr-app status | grep -q '"errors": \[\]' || { echo "panel-shot: app errors:" >&2; herdr-app status >&2; exit 1; }
[ -n "${PS_HOLD:-}" ] && { echo "$T"; sleep "$PS_HOLD"; }
herdr-app shot "$out"
