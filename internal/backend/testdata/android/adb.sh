#!/bin/sh
set -eu
root=$1
shift
if [ "$1" = -H ]; then test "$2" = localhost; shift 2; fi
printf '%s\n' "adb $*" >> "$root/calls"
value_or() {
    if [ -f "$root/$1" ]; then cat "$root/$1"; else printf '%s\n' "$2"; fi
}
case "$1" in
version) echo 'Android Debug Bridge version 1.0.41'; exit;;
connect)
    test "$#" = 2
    rm -f "$root/disconnected-$2"
    # wifi-SERIAL: a paired Wi-Fi phone that adb lists once connected (its phone-SERIAL line)
    if [ -f "$root/wifi-$2" ]; then cp "$root/wifi-$2" "$root/phone-$2"; fi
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
        if [ -e "$root/emu-register-next-$port" ]; then
            rm "$root/emu-register-next-$port"
            printf 'emulator-%s offline transport_id:%s\n' "$port" "$port"
            continue
        fi
        printf 'emulator-%s device product:fake transport_id:%s\n' "$port" "$port"
    done
    # phone-SERIAL: a physical phone, "STATE TRANSPORT_ID RO.SERIALNO" (STATE: device, unauthorized, offline, no-permissions)
    for f in "$root"/phone-*; do
        [ -f "$f" ] || continue
        read -r state tid serialno < "$f"
        if [ "$state" = no-permissions ]; then state='no permissions (user in plugdev group; are your udev rules wrong?);'; fi
        printf '%s %s usb:1-1 product:phone model:Phone transport_id:%s\n' "${f##*/phone-}" "$state" "$tid"
    done
    exit;;
forward)
    # forwards: the adb server's forward list ("SERIAL tcp:PORT localabstract:NAME" lines)
    test "$2" = --list
    if [ -f "$root/forwards" ]; then cat "$root/forwards"; fi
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
        # geo-ko: a console that refuses the fix, as it answers malformed coordinates
        'emu geo fix '*)
            printf '%s\n' "$*" >> "$root/geo"
            if [ -e "$root/geo-ko" ]; then printf 'KO: bad GPS coordinates\r\n'; else printf 'OK\r\n'; fi;;
        'emu finger touch '*)
            [ "$#" = 4 ]
            printf '%s\n' "$4" >> "$root/biometric-fingers-$port"
            # biometric-dump-fail-after-touch: N, the dumps right after each touch that fail (the page is animating)
            if [ -e "$root/biometric-dump-fail-after-touch" ]; then cp "$root/biometric-dump-fail-after-touch" "$root/biometric-dump-failing"; fi
            if [ "$4" = 1 ] && [ "$(value_or "biometric-step-$port" '')" = sensor ]; then
                n=$(value_or "biometric-touches-$port" 0)
                echo $((n + 1)) > "$root/biometric-touches-$port"
                if [ "$n" = 2 ]; then
                    touch "$root/biometric-enrolled-$port"
                    if [ -e "$root/biometric-count-first" ]; then echo finishing; else echo added; fi > "$root/biometric-step-$port"
                fi
            fi
            printf 'OK\r\n';;
        'emu sensor get acceleration')
            printf 'acceleration = %s\r\nOK\r\n' "$(value_or acceleration '0:9.8:0')";;
        'emu sensor set acceleration '*)
            # sensor-ko: fail on the second pulse, after the first changed the sensor.
            if [ -e "$root/sensor-ko" ] && [ "$5" = '-30:0:0' ]; then
                printf 'KO: acceleration unavailable\r\n'
            else
                printf '%s\n' "$5" > "$root/acceleration"
                printf 'OK\r\n'
            fi;;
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
for f in "$root"/phone-*; do
    [ -f "$f" ] || continue
    read -r state tid serialno < "$f"
    if [ "$tid" = "$num" ] && [ "$state" = device ]; then group=phone; phone=${f##*/phone-}; break; fi
done
pkgs="$root/pkgs-$num"
test -n "${group:-}"
case "$1" in
shell)
    [ "$#" = 2 ]
    case "$2" in
    "'pm' 'path' 'dev.graftdeck.nfchelper'")
        [ -f "$root/nfc-helper-$num.apk" ] && echo 'package:/data/app/graftdeck-nfc/base.apk';;
    "'sha256sum' '/data/app/graftdeck-nfc/base.apk'")
        if command -v sha256sum >/dev/null; then
            sha256sum "$root/nfc-helper-$num.apk"
        else
            shasum -a 256 "$root/nfc-helper-$num.apk"
        fi;;
    "'am' 'start' '-W' '-n' 'dev.graftdeck.nfchelper/.Present' '--es' 'target' "*)
        eval "set -- $2"
        [ "$#" = 11 ] && [ "$9" = --es ] && [ "${10}" = tag ]
        target=$8
        encoded=${11}
        printf '%s\n' "$target" > "$root/nfc-target"
        case $((${#encoded} % 4)) in
            2) encoded="$encoded==" ;;
            3) encoded="$encoded=" ;;
        esac
        printf '%s' "$encoded" | tr -- '_-' '/+' | base64 -d > "$root/nfc-presented"
        id=$(sed -n 's/.*"id":"\([^"]*\)".*/\1/p' "$root/nfc-presented")
        test -n "$id"
        if [ -f "$root/nfc-app-only" ]; then uid=10101; else uid=10100; fi
        printf '12-15 01:02:03.000001 %s 123 123 I GraftdeckNFC: {"id":"%s","event":"delivered","package":"%s","activity":".NFC","action":"android.nfc.action.NDEF_DISCOVERED"}\n' "$uid" "$id" "$target" >> "$root/nfc-log"
        printf '12-15 01:02:03.000002 u0_a101 124 124 I GraftdeckNFC: {"id":"%s","event":"library","package":"%s"}\n' "$id" "$target" >> "$root/nfc-log"
        if [ -f "$root/nfc-fail-after-dispatch" ]; then exit 1; fi
        printf 'Status: ok\nComplete\n';;
    "'am' 'broadcast' '-p' "*" '-a' 'dev.graftdeck.nfc.REMOVE' '--es' 'id' "*)
        eval "set -- $2"
        printf '%s %s\n' "$4" "$9" >> "$root/nfc-removed"
        echo 'Broadcast completed: result=0';;
    "'cmd' 'package' 'list' 'packages' '-U' '--user' "*)
        eval "set -- $2"
        pkg=$8
        case "$pkg" in
            dev.graftdeck.nfchelper) uid=10100;;
            com.android.settings) user=$7; test "$user" != current; uid=$((user*100000+10001));;
            *) uid=10101;;
        esac
        printf 'package:%s uid:%s\n' "$pkg" "$uid";;
    "'dumpsys' 'package' 'io.appium.uiautomator2.server'"|"'dumpsys' 'package' 'io.appium.uiautomator2.server.test'")
        pkg=${2##* }; pkg=${pkg#\'}; pkg=${pkg%\'}
        if [ -f "$root/$pkg-$num" ]; then printf '    versionName=%s\n' "$(cat "$root/$pkg-$num")"; fi;;
    "'pm' 'path' 'io.appium.uiautomator2.server.test'")
        [ -f "$root/uia2-runner-$num.apk" ]
        echo 'package:/data/app/graftdeck-uia2-runner/base.apk';;
    "'sha256sum' '/data/app/graftdeck-uia2-runner/base.apk'")
        if command -v sha256sum >/dev/null; then
            sha256sum "$root/uia2-runner-$num.apk"
        else
            shasum -a 256 "$root/uia2-runner-$num.apk"
        fi;;
    "'am' 'instrument' '-w' '-e' 'disableAnalytics' 'true' 'io.appium.uiautomator2.server.test/androidx.test.runner.AndroidJUnitRunner'")
        printf '%s\n' "$$" > "$root/uia2-$num.pid"
        exec sleep 20;;
    "'am' 'force-stop' 'io.appium.uiautomator2.server'")
        touch "$root/uia2-force-stop-$num";;
    "'getprop' 'ro.serialno'")
        if [ -e "$root/wrong-serial" ]; then echo other-device; elif [ "$group" = phone ]; then echo "$serialno"; else echo "$group"; fi;;
    "'getprop' 'sys.boot_completed'")
        if [ -e "$root/never-boot" ]; then echo 0; else echo 1; fi;;
    "'getprop' 'persist.sys.locale'") value_or locale 'en-US';;
    "'getprop' 'ro.product.locale'") value_or default-locale 'en-GB';;
    "'settings' 'get' 'system' 'system_locales'") value_or system-locales null;;
    "'getprop' 'persist.sys.timezone'") value_or timezone 'Etc/UTC';;
    # alarm-mode: unsupported, missing, or denied. Otherwise set-timezone is advertised and works.
    "'cmd' 'alarm' 'help'")
        case "$(value_or alarm-mode supported)" in
            unsupported) echo 'No commands.';;
            missing) echo "cmd: Can't find service: alarm" >&2; exit 1;;
            *) printf 'Alarm manager commands:\n  set-timezone TIMEZONE\n';;
        esac;;
    "'cmd' 'alarm' 'set-timezone' '"*"'")
        if [ "$(value_or alarm-mode supported)" = denied ]; then echo 'Permission denied' >&2; exit 1; fi
        zone=${2##* }; zone=${zone#\'}; zone=${zone%\'}
        printf '%s\n' "$zone" > "$root/timezone";;
    "'setprop' 'persist.sys.timezone' '"*"'")
        zone=${2##* }; zone=${zone#\'}; zone=${zone%\'}
        if [ ! -e "$root/timezone-ignore" ]; then printf '%s\n' "$zone" > "$root/timezone"; fi;;
    "'cmd' 'uimode' 'night'") printf 'Night mode: %s\n' "$(value_or night no)";;
    "'cmd' 'uimode' 'night' 'yes'") echo yes > "$root/night";;
    "'cmd' 'uimode' 'night' 'no'") echo no > "$root/night";;
    "'settings' 'get' 'system' 'font_scale'"|"'settings' 'get' 'global' '"*"_scale'")
        key=${2##* }; key=${key#\'}; key=${key%\'}
        value_or "$key" null;;
    "'settings' 'put' 'system' 'font_scale' "*|"'settings' 'put' 'global' '"*"_scale' "*)
        key=${2% *}; key=${key##* }; key=${key#\'}; key=${key%\'}
        val=${2##* }; val=${val#\'}; val=${val%\'}
        if [ -e "$root/animation-scale-denied" ] && [ "$key:$val" = transition_animation_scale:0 ]; then
            echo 'Animation scale denied' >&2; exit 1
        fi
        printf '%s\n' "$val" > "$root/$key";;
    "'settings' 'delete' 'global' '"*"_scale'")
        key=${2##* }; key=${key#\'}; key=${key%\'}
        rm -f "$root/$key";;
    # the home screen's activity, as Cuttlefish's launcher answers it
    "'cmd' 'package' 'resolve-activity' '--brief' '-a' 'android.intent.action.MAIN' '-c' 'android.intent.category.HOME'")
        printf 'priority=0 preferredOrder=0 match=0x108000 specificIndex=-1 isDefault=false\ncom.android.launcher3/.uioverrides.QuickstepLauncher\n';;
    "'cmd' 'package' 'resolve-activity' "*) printf 'priority=0\ncom.example.graftdeck/.MainActivity\n';;
    # front-app: the package whose activity is resumed (the launcher's when absent); old-dumpsys: Android 9's field
    "'dumpsys' 'activity' 'activities'")
        pkg=$(value_or front-app com.android.launcher3)
        if [ -e "$root/old-dumpsys" ]; then field='mResumedActivity:'; else field='topResumedActivity='; fi
        printf 'ACTIVITY MANAGER ACTIVITIES (dumpsys activity activities)\nDisplay #0 (activities from top to bottom):\n  * Task{c1 #8 type=standard A=10123:%s}\n      %sActivityRecord{243161791 u0 %s/.MainActivity t8}\n' "$pkg" "$field" "$pkg";;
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
    "'pm' 'list' 'packages' '"*)
        # a phone's apps (pkgs-TRANSPORT, one package a line), filtered by substring as pm does
        test "$group" = phone
        filter=${2##* }; filter=${filter#\'}; filter=${filter%\'}
        if [ -f "$pkgs" ]; then grep -F -- "$filter" "$pkgs" | sed 's/^/package:/' || :; fi;;
    "'pidof' '-s' 'com.example.graftdeck'") if [ -e "$root/app-stopped" ]; then exit 1; fi; value_or app-pid 321;;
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
    "'wm' 'size'") printf '%s\n' "$(value_or wm-size 'Physical size: 720x1348')";;
    # rotation: what `wm user-rotation` answers ("lock N"; free without the file)
    "'wm' 'user-rotation'") if [ -f "$root/rotation" ]; then cat "$root/rotation"; else echo free; fi;;
    "'wm' 'user-rotation' 'lock' '"[0-3]"'") eval "set -- $2"; echo "lock $4" > "$root/rotation";;
    "'settings' 'get' 'system' 'user_rotation'") echo 2;;
    # pm clear answers Failed with exit status 0 for a package it does not know
    "'pm' 'clear' 'com.example.graftdeck'") echo 'Success'; touch "$root/cleared";;
    "'pm' 'clear' "*) echo 'Failed';;
    "'pm' 'grant' 'com.example.graftdeck' 'android.permission."*|"'pm' 'revoke' 'com.example.graftdeck' 'android.permission."*)
        if [ -e "$root/permission-denied" ]; then echo 'Permission not requested by package' >&2; exit 1; fi;;
    "'pm' 'help'")
        if [ -e "$root/scoped-permission-reset" ]; then echo '  reset-permissions PACKAGE'
        else printf '  reset-permissions\n    Revert all runtime permissions to their default state.\n'; fi;;
    "'pm' 'reset-permissions'"*)
        if [ ! -e "$root/scoped-permission-reset" ]; then touch "$root/global-permission-reset"; exit; fi
        [ "$2" = "'pm' 'reset-permissions' 'com.example.graftdeck'" ];;
    # dropbox-TAG: the entries `dumpsys dropbox --print TAG` prints
    "'dumpsys' 'dropbox' '--print' "*)
        eval "set -- $2"
        echo 'Drop box contents: 3 entries'
        if [ -f "$root/dropbox-$4" ]; then cat "$root/dropbox-$4"; else echo '(No entries found.)'; fi;;
    "'am' 'get-current-user'") value_or "biometric-user-$num" 0;;
    "'dumpsys' 'window'")
        step=$(value_or "biometric-step-$num" '')
        user=$(value_or "biometric-user-$num" 0)
        printf 'mTopFocusedDisplayId=0\n  mFocusedApp=ActivityRecord{abcd u%s com.android.settings/.Biometrics t3}\n' "$user"
        owner=com.android.settings
        uid=10001
        if [ "$step" = "$(value_or biometric-steal-focus '')" ] && [ -n "$step" ] &&
           [ "$(value_or "biometric-touches-$num" 0)" = "$(value_or biometric-steal-after-touches 0)" ]; then
            if [ ! -f "$root/biometric-spoof-package" ]; then owner=com.example.app; fi
            uid=10002
        fi
        # biometric-focus-null: N, the window dumps after the first touch that show no focused window (a page changing)
        nulls=$(value_or biometric-focus-null 0)
        if [ "$nulls" -gt 0 ] && [ "$(value_or "biometric-touches-$num" 0)" -gt 0 ]; then
            echo $((nulls - 1)) > "$root/biometric-focus-null"
            printf '  mCurrentFocus=null\n'; exit 0
        fi
        printf '  mCurrentFocus=Window{abcd u%s com.android.settings/.Biometrics}\n' "$user"
        printf '  Window #0 Window{deff u%s com.android.settings/.Other}:\n    mOwnerUid=%s package=com.android.settings appop=NONE\n' "$user" "$((user*100000+10001))"
        printf '  Window #1 Window{abcd u%s com.android.settings/.Biometrics}:\n    mOwnerUid=%s showForAllUsers=false package=%s appop=NONE\n' "$user" "$((user*100000+uid))" "$owner";;
    "'dumpsys' 'fingerprint'")
        count=0
        if [ -e "$root/biometric-enrolled-$num" ] && [ ! -e "$root/biometric-report-zero" ]; then count=1; fi
        printf 'Fingerprint provider\n{"prints":[{"id":0,"count":%s}]}\nHAL deaths since last reboot: 0\n' "$count"
        if [ "$(value_or "biometric-step-$num" '')" = finishing ]; then echo added > "$root/biometric-step-$num"; fi;;
    "'locksettings' "*)
        eval "set -- ${2% 2>&1}"
        [ "$3" = --user ]
        suffix=$num
        if [ "$4" != 0 ]; then suffix="$num-u$4"; fi
        pin="$root/biometric-pin-$suffix"
        case "$2" in
            set-pin)
                [ "$#" = 5 ] && [ "$5" = 1111 ]
                if [ -e "$root/biometric-foreign-at-set" ]; then echo 1111 > "$pin"; fi
                if [ -e "$pin" ]; then
                    echo "java.lang.IllegalArgumentException: Credential can't be null or empty" >&2
                    exit 255
                fi
                if [ -e "$root/biometric-check-pending" ] &&
                   ! grep -q '"state":"pending"' "$root"/state/*.fingerprint-pins/*.json; then
                    touch "$root/biometric-no-pending"
                    exit 24
                fi
                mode=$(value_or biometric-set-pin-mode '')
                if [ "$mode" = uncommitted ]; then exit 1; fi
                echo 1111 > "$pin"
                case "$mode" in
                    interrupted) exec sleep 8;;
                    error) exit 1;;
                    unexpected) echo 'Unknown set-pin response';;
                    *) echo "Pin set to '1111'";;
                esac;;
            verify|clear)
                action=$2
                if [ "$#" = 4 ]; then
                    [ "$action" = verify ]
                    if [ -e "$pin" ]; then echo "Credential can't be null or empty"; exit 255; fi
                    echo 'Lock credential verified successfully'
                else
                    [ "$#" = 6 ] && [ "$5" = --old ] && [ "$6" = 1111 ]
                    if [ "$action" = verify ] && [ -e "$root/biometric-fail-verify" ]; then exit 1; fi
                    case "$(value_or "biometric-pin-$suffix" '')" in
                        1111) ;;
                        '') echo 'Old password provided but user has no password'; exit 255;;
                        *) echo "Old password '1111' didn't match"; exit 255;;
                    esac
                    if [ "$action" = verify ]; then
                        echo 'Lock credential verified successfully'
                    else
                        rm -f "$pin" "$root/biometric-enrolled-$num" "$root/biometric-touches-$num" "$root/biometric-step-$num"
                        echo 'Lock credential cleared'
                    fi
                fi;;
            *) exit 23;;
        esac;;
    "'am' 'start' '--user' "*" '-a' 'android.settings.FINGERPRINT_ENROLL' '-p' 'com.android.settings'")
        if [ -e "$root/biometric-fail-open" ]; then echo 'Error: Settings unavailable'; exit 1; fi
        eval "set -- ${2% 2>&1}"
        suffix=$num
        if [ "$4" != 0 ]; then suffix="$num-u$4"; fi
        [ "$(cat "$root/biometric-pin-$suffix")" = 1111 ]
        echo pin > "$root/biometric-step-$num";;
    "'uiautomator' 'dump' "*)
        [ -f "$root/biometric-step-$num" ] || exit 23
        eval "set -- $2"
        # biometric-app-first-N: the app under test stays in front for N more dumps (the wizard is still opening)
        failing=$(value_or biometric-dump-failing 0)
        if [ "$failing" -gt 0 ]; then echo $((failing - 1)) > "$root/biometric-dump-failing"; echo 'ERROR: could not get idle state.' >&2; exit 1; fi
        late=$(value_or biometric-app-first '')
        if [ -n "$late" ] && [ "$late" -gt 0 ]; then echo $((late - 1)) > "$root/biometric-app-first"; cp "$root/biometric-app.xml" "$3"
        else cp "$root/biometric-$(cat "$root/biometric-step-$num").xml" "$3"; fi;;
    "'rm' '-f' '--' "*)
        [ -f "$root/biometric-step-$num" ] || exit 23
        eval "set -- $2"
        rm -f -- "$4";;
    "'input' "*)
        input=$(sh -c "set -- $2; printf '%s' \"\$*\"")
        printf '%s\n' "$input" >> "$root/input"
        step="$root/biometric-step-$num"
        if [ -f "$step" ]; then
            case "$(cat "$step"):$input" in
                'pin:input text 1111') echo pin-entered > "$step";;
                'pin-entered:input keyevent 66') echo more > "$step";;
                'more:input tap 30 30') echo agreement > "$step";;
                'agreement:input tap 30 90') echo sensor > "$step";;
                'added:input tap 30 150') echo done > "$step";;
            esac
        fi;;
    *) exit 23;;
    esac;;
install)
    if [ "$3" = -g ]; then
        [ "$2" = -r ]
        if [ "$4" = -t ]; then apk=$5; else apk=$4; fi
        [ -s "$apk" ]
        case "${apk##*/}" in
            appium-uiautomator2-server-v*.apk)
                [ "$#" = 4 ]
                version=${apk##*/appium-uiautomator2-server-v}; version=${version%.apk}
                echo "$version" > "$root/io.appium.uiautomator2.server-$num";;
            appium-uiautomator2-server-debug-androidTest.apk)
                [ "$#" = 5 ] && [ "$4" = -t ]
                echo null > "$root/io.appium.uiautomator2.server.test-$num"
                cp "$apk" "$root/uia2-runner-$num.apk";;
            *) exit 27;;
        esac
        echo Success
        exit
    fi
    # the instrumentation and Maestro installs add -t (test APKs)
    apk=$3; if [ "$apk" = -t ]; then apk=$4; fi
    [ "$2" = -r ] && [ -s "$apk" ]
    case "${apk##*/}" in
        graftdeck-nfc-*.apk)
            cp "$apk" "$root/nfc-helper-$num.apk"
            echo 1 >> "$root/nfc-installs";;
    esac
    if [ -e "$root/fail-install" ]; then echo 'Failure [INSTALL_FAILED_INVALID_APK]'; exit; fi
    # install-hold: an install that, once begun (install-started), waits for install-go (at most 10 s)
    if [ -e "$root/install-hold" ]; then
        touch "$root/install-started"
        n=0
        while [ ! -e "$root/install-go" ]; do n=$((n + 1)); [ "$n" -le 200 ] || exit 1; sleep 0.05; done
    fi
    if [ "$group" = phone ] && ! grep -qx com.example.graftdeck "$pkgs" 2>/dev/null; then echo com.example.graftdeck >> "$pkgs"; fi
    echo Success;;
uninstall)
    if [ "$group" = phone ]; then
        if [ -e "$root/fail-uninstall" ]; then echo 'Failure [DELETE_FAILED_INTERNAL_ERROR]'; exit; fi
        grep -qx -- "$2" "$pkgs"
        grep -vx -- "$2" "$pkgs" > "$pkgs.new" || :; mv "$pkgs.new" "$pkgs"
    else
        [ "$2" = com.example.graftdeck ]
    fi
    echo Success;;
forward)
    if [ "$2" = --no-rebind ]; then
        [ "$4" = tcp:6790 ]
        if [ -e "$root/uia2-forward-hold" ]; then
            touch "$root/uia2-forward-started"
            n=0
            while [ ! -e "$root/uia2-forward-go" ]; do n=$((n + 1)); [ "$n" -le 200 ] || exit 1; sleep 0.05; done
        fi
        port=${3#tcp:}
        if [ "$port" = 0 ]; then port=$(value_or uia2-port 8211); fi
        if [ -f "$root/forwards" ] && grep -q " tcp:$port " "$root/forwards"; then exit 1; fi
        printf '%s tcp:%s tcp:6790\n' "${phone:-localhost:$((6519+num))}" "$port" >> "$root/forwards"
        if [ "$3" = tcp:0 ]; then echo "$port"; fi
        exit
    fi
    [ "$2" = --remove ]
    grep -v " $3 " "$root/forwards" > "$root/forwards.new" || :; mv "$root/forwards.new" "$root/forwards";;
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
    cat)
        [ -f "$root/biometric-step-$num" ] || exit 1
        cat -- "$3";;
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
    if [ "$*" = 'logcat -d -b main -v threadtime -v uid -v usec -s GraftdeckNFC:I' ]; then
        if [ -f "$root/nfc-log" ]; then grep ' GraftdeckNFC' "$root/nfc-log" || true; fi
        exit
    fi
    if [ "$*" = 'logcat -b main -t 256 -v threadtime -v uid -v usec -s GraftdeckNFC:I' ]; then
        # as logcat does: the count applies to the whole buffer, before the tag filter
        if [ -f "$root/nfc-log" ]; then tail -n 256 "$root/nfc-log" | grep ' GraftdeckNFC' || true; fi
        exit
    fi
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
