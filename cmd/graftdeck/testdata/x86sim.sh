#!/bin/sh
# Engine fixture for the CLI. Files in the temporary engine directory represent its devices.
set -eu
root=${TEST_GRAFTDECK_ENGINE_DIR:?}

case "$1 ${2-}" in
    "shell "*)
        case "$2" in
            'for p in '*) exit 0 ;; # There are no engine processes to kill.
            'command -v ffmpeg '*) echo missing ;;
            'ls -1 '*x86sim/runtimes*) echo ios-27.2-24B8117-arm64 ;;
            'nproc; '*) printf '2\n8388608\n4194304\nFixture Linux\n' ;;
            *) exec /bin/sh -c "$2" ;;
        esac
        ;;
    "check ")
        if [ -f "$root/unhealthy" ]; then
            echo "FAIL Runtimes: fixture runtime missing"
            exit 1
        fi
        echo "ok   Runtimes: fixture iOS"
        ;;
    "dev status")
        printf '%s\n' "ok      iOS SDK    Xcode 27.2 (27B52)" "missing Swift    fixture compiler missing" "        -> install Swift"
        ;;
    "device create")
        if [ -f "$root/runtime-unavailable" ]; then
            echo "fixture runtime unavailable" >&2
            exit 1
        fi
        [ "$3" = --model ] && [ "$5" = --ios ] || exit 2
        printf '%s\n%s\n' "$4" "$6" > "$root/$7"
        ;;
    "device delete")
        [ "$4" = --stop ] || exit 2
        if [ -f "$root/$3.release-blocked" ]; then
            echo "fixture device is still in use" >&2
            exit 1
        fi
        rm "$root/$3"
        ;;
    "device list")
        for blocked in "$root"/*.release-blocked; do
            [ -f "$blocked" ] || continue
            phone=${blocked##*/}
            printf 'running %s\n' "${phone%.release-blocked}"
        done
        ;;
    "start "*)
        [ -f "$root/$2" ]
        ;;
    "--phone "*)
        [ -f "$root/$2" ] || { echo "no such fixture device: $2" >&2; exit 2; }
        case "$3" in
            wait) [ "$4" = home ] ;;
            snapshot)
                printf '{"schema":1,"phone":"%s","front":["com.apple.springboard"],"elements":[{"app":"com.apple.springboard","layer":"home","role":"icon","label":"Safari"}]}\n' "$2"
                ;;
            listapps) [ "$4" = --json ] && cat "$root/apps.json" ;;
            terminate) printf '%s\n' "$4" > "$root/$2.terminated" ;;
            logs) [ "$5" = --lines ] && printf '%s: last %s lines\n' "$4" "$6" ;;
            screenshot) cp "$root/screen.png" "$4" ;;
            record)
                case "$4" in
                    start) [ "$6" = --max ] && printf '%s\n' "$7" > "$root/$2.recording" ;;
                    stop) echo "fixture encoder failed" >&2; exit 1 ;;
                    *) exit 2 ;;
                esac
                ;;
            *) exit 2 ;;
        esac
        ;;
    *) echo "unexpected fake engine request: $*" >&2; exit 2 ;;
esac
