#!/bin/sh
set -eu
root=$1
shift
if [ "$1" = -H ]; then test "$2" = localhost; shift 2; fi
printf '%s\n' "adb $*" >> "$root/calls"
case "$1" in
version) echo 'Android Debug Bridge version 1.0.41'; exit;;
connect)
    test "$#" = 2
    echo "connected to $2"; exit;;
devices)
    test "$2" = -l
    echo 'List of devices attached'
    for f in "$root"/group-*; do
        [ -f "$f" ] || continue
        read -r id name state num < "$f"
        if [ "$state" = Running ]; then
            printf 'localhost:%s device product:fake transport_id:%s\n' "$((6519+num))" "$num"
        fi
    done
    for f in "$root"/emu-[0-9]*; do
        [ -f "$f" ] || continue
        port=${f##*-}
        printf 'emulator-%s device product:fake transport_id:%s\n' "$port" "$port"
    done
    exit;;
-s)
    port=${2#emulator-}
    test "$port" != "$2"
    file="$root/emu-$port"
    test -f "$file"
    shift 2
    case "$*" in
        'emu avd path') printf '%s\r\nOK\r\n' "$(cat "$file")";;
        'emu kill') if [ ! -e "$root/linger" ]; then rm "$file"; fi;;
        *) exit 26;;
    esac
    exit;;
esac
[ "$1" = -t ]
num=$2
shift 2
for f in "$root"/group-*; do
    [ -f "$f" ] || continue
    read -r id model state n < "$f"
    if [ "$n" = "$num" ] && [ "$state" = Running ]; then group=$id; break; fi
done
if [ -f "$root/emu-$num" ]; then group=emulator; fi
test -n "${group:-}"
case "$1" in
shell)
    [ "$#" = 2 ]
    case "$2" in
    "'getprop' 'ro.serialno'")
        if [ -e "$root/wrong-serial" ]; then echo other-device; else echo "$group"; fi;;
    "'getprop' 'sys.boot_completed'")
        if [ -e "$root/never-boot" ]; then echo 0; else echo 1; fi;;
    "'cmd' 'package' 'resolve-activity' "*) printf 'priority=0\ncom.example.graftdeck/.MainActivity\n';;
    "'am' 'start' '-W' '-n' 'com.example.graftdeck/.MainActivity'")
        if [ -e "$root/launch-timeout" ]; then printf 'Status: timeout\nLaunchState: UNKNOWN (-1)\nWaitTime: 51191\nComplete\n'
        else echo 'Status: ok'; fi;;
    "'am' 'force-stop' 'com.example.graftdeck'") ;;
    "'pm' 'list' 'packages' '-3'") echo 'package:com.example.graftdeck';;
    "'pm' 'list' 'packages' '-s'") echo 'package:android';;
    "'pidof' '-s' 'com.example.graftdeck'") if [ -e "$root/app-stopped" ]; then exit 1; fi; echo 321;;
    "'cmd' 'package' 'list' 'packages' '-U' 'com.example.graftdeck'")
        printf 'package:com.example.graftdeck.test uid:10124\npackage:com.example.graftdeck uid:10123\n';;
    "'sh' '-c' "*) printf '%s\n' "$2" >> "$root/awake";;
    "'wm' 'size'") printf 'Physical size: 720x1348\n';;
    "'input' "*) sh -c "set -- $2; printf '%s\n' \"\$*\"" >> "$root/input";;
    *) exit 23;;
    esac;;
install)
    [ "$2" = -r ] && [ -s "$3" ]
    if [ -e "$root/fail-install" ]; then echo 'Failure [INSTALL_FAILED_INVALID_APK]'; else echo Success; fi;;
uninstall) [ "$2" = com.example.graftdeck ]; echo Success;;
exec-out)
    case "$2" in
    screenrecord)
        [ "$3 $4 $6 $#" = '--output-format=h264 --time-limit=180 - 6' ]
        case "$5" in --bit-rate=[1-9]*) ;; *) exit 25;; esac
        cat "$root/stream.h264"
        if [ -e "$root/stream-hold" ]; then exec sleep 60; fi;;
    *)
        [ "$2 $3" = 'screencap -p' ]
        cat "$root/frame.png";;
    esac;;
logcat)
    if [ "$*" = 'logcat -d -b main -b crash -v threadtime -v uid' ]; then
        printf '12-13 03:55:41.000  1000   547   599 I AppsFilter: com.example.graftdeck/10123 BLOCKED\n'
        printf '12-13 03:55:42.000 10123  3422  3422 I App: Earlier app log line\n'
        printf '12-13 03:55:43.000 10124  3500  3500 I Test: the test package\n'
        printf '12-13 03:55:44.000 10123  3422  3427 E App: Last app log line\n'
        exit 0
    fi
    [ "$2 $3 $4" = '-v threadtime --pid=321' ]
    [ "$5" = -t ] || [ "$5" = -T ]
    echo 'App log line';;
*) exit 24;;
esac
