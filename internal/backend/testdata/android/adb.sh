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
    rm -f "$root/disconnected-$2"
    echo "connected to $2"; exit;;
disconnect)
    # a disconnected endpoint is not listed until it is connected again, as with a real adb server
    test "$#" = 2
    # disconnect-ignored: an adb that keeps listing the endpoint
    if [ ! -e "$root/disconnect-ignored" ]; then touch "$root/disconnected-$2"; fi
    echo "disconnected $2"; exit;;
devices)
    test "$2" = -l
    echo 'List of devices attached'
    for f in "$root"/group-*; do
        [ -f "$f" ] || continue
        read -r id name state num < "$f"
        if [ -e "$root/disconnected-localhost:$((6519+num))" ]; then continue; fi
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
        # launch-cut: the ADB connection closed while am waited (a release), so only its first line came
        if [ -e "$root/launch-cut" ]; then
            if [ -f "$root/on-launch-cut" ]; then sh "$root/on-launch-cut"; fi
            echo 'Starting: Intent { cmp=com.example.graftdeck/.MainActivity }'
        elif [ -e "$root/launch-timeout" ]; then printf 'Status: timeout\nLaunchState: UNKNOWN (-1)\nWaitTime: 51191\nComplete\n'
        else echo 'Status: ok'; fi;;
    "'am' 'force-stop' 'com.example.graftdeck'") ;;
    "'pm' 'list' 'packages' '-3'") echo 'package:com.example.graftdeck';;
    "'pm' 'list' 'packages' '-s'") echo 'package:android';;
    "'pidof' '-s' 'com.example.graftdeck'") if [ -e "$root/app-stopped" ]; then exit 1; fi; echo 321;;
    "'cmd' 'package' 'list' 'packages' '-U' 'com.example.graftdeck'")
        printf 'package:com.example.graftdeck.test uid:10124\npackage:com.example.graftdeck uid:10123\n';;
    "'sh' '-c' "*) printf '%s\n' "$2" >> "$root/awake";;
    "'id' '-u'") if [ -e "$root/rooted-$num" ]; then echo 0; else echo 2000; fi;;
    "'date' '+%s'")
        skew=0
        if [ -f "$root/clock-$num" ]; then read -r skew < "$root/clock-$num"; fi
        echo $(( $(date +%s) - skew ));;
    "'date' '-u' '@'"[0-9]*)
        if [ ! -e "$root/rooted-$num" ]; then echo 'date: cannot set date: Operation not permitted' >&2; exit 1; fi
        # clock-ignore-N: the next N sets exit 0 and leave the clock as it was
        if [ -f "$root/clock-ignore" ] && read -r n < "$root/clock-ignore" && [ "$n" -gt 0 ]; then
            echo $((n - 1)) > "$root/clock-ignore"; echo 'Sun Dec 13 00:00:00 UTC 2026'; exit 0
        fi
        rm -f "$root/clock-$num";;
    "'wm' 'size'") printf 'Physical size: 720x1348\n';;
    "'input' "*) sh -c "set -- $2; printf '%s\n' \"\$*\"" >> "$root/input";;
    *) exit 23;;
    esac;;
install)
    [ "$2" = -r ] && [ -s "$3" ]
    if [ -e "$root/fail-install" ]; then echo 'Failure [INSTALL_FAILED_INVALID_APK]'; else echo Success; fi;;
uninstall) [ "$2" = com.example.graftdeck ]; echo Success;;
root)
    if [ -e "$root/no-root" ]; then echo 'adbd cannot run as root in production builds' >&2; exit 1; fi
    touch "$root/rooted-$num"; echo 'restarting adbd as root';;
unroot)
    # unroot-fail-N: the next N unroot calls fail as a restarting adbd did once
    if [ -f "$root/unroot-fail" ] && read -r n < "$root/unroot-fail" && [ "$n" -gt 0 ]; then
        echo $((n - 1)) > "$root/unroot-fail"; echo 'adb: unable to connect for unroot: closed' >&2; exit 1
    fi
    rm -f "$root/rooted-$num"; echo 'restarting adbd as non root';;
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
