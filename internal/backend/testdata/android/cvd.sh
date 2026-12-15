#!/bin/sh
set -eu
root=$1
shift
printf '%s\n' "cvd $*" >> "$root/calls"
group=
case "$1" in --group_name=*) group=${1#*=}; shift;; esac
model=
case "$1" in --instance_name=*) model=${1#*=}; shift;; esac
cmd=$1
shift
case "$cmd" in
version) printf 'Cuttlefish test 1.57.15\n';;
fleet)
    if [ -f "$root/bad-fleet" ]; then printf '{"bad":true}\n'; exit; fi
    printf '{"groups":['
    comma=
    for f in "$root"/group-*; do
        [ -f "$f" ] || continue
        read -r id model state num < "$f"
        port=0
        if [ "$state" = Running ]; then port=$((6519+num)); fi
        printf '%s{"group_name":"%s"' "$comma" "$id"
        if [ -f "$root/nfc-assembly-$id" ]; then
            printf ',"assembly_dir":"%s"' "$(cat "$root/nfc-assembly-$id")"
        fi
        printf ',"instances":[{"instance_name":"%s","status":"%s","adb_port":%s}]}' "$model" "$state" "$port"
        comma=,
    done
    printf ']}\n';;
create)
    [ -n "$group" ] && [ ! -e "$root/group-$group" ]
    num= host= product= stopped=
    for arg; do
        case "$arg" in
        --base_instance_num=*) num=${arg#*=};;
        --host_path=*) host=${arg#*=};;
        --product_path=*) product=${arg#*=};;
        --nostart) stopped=1;;
        --num_instances=1) ;;
        *) exit 19;;
        esac
    done
    [ -n "$stopped" ] && [ -n "$num" ] && [ -n "$model" ] && [ "$host" = "$product" ] && [ -s "$host/boot.img" ]
    printf '%s %s Stopped %s\n' "$group" "$model" "$num" > "$root/group-$group"
    if [ -f "$root/partial-create" ]; then echo "create failed after reserving group" >&2; exit 1; fi;;
start)
    file="$root/group-$group"
    read -r id model state num < "$file"
    [ "$state" = Stopped ]
    printf '%s\n' "$@" | grep -qx -- "--serial_number=$group"
    rm -f "$root/rooted-$num"
    for arg; do
        case "$arg" in
        --snapshot_path=*)
            snap=${arg#*=}
            # spares-at-restore-from names the spare records file to copy as the restore starts; slow-restore holds it
            if [ -f "$root/spares-at-restore-from" ]; then cp "$(cat "$root/spares-at-restore-from")" "$root/spares-at-restore"; fi
            if [ -f "$root/slow-restore" ]; then sleep "$(cat "$root/slow-restore")"; fi
            if [ -f "$root/fail-restore" ]; then echo "restore failed" >&2; exit 1; fi
            [ -s "$snap/assembly/cuttlefish_config.json" ]
            read -r taken < "$snap/num"
            if [ "$taken" != "$num" ]; then echo "Expected \"target_num\" == \"snapshot_num\" but was $num vs $taken" >&2; exit 1; fi
            # the guest clock stays at the snapshot's time
            echo 30 > "$root/clock-$num";;
        esac
    done
    printf '%s %s Running %s\n' "$id" "$model" "$num" > "$file";;
snapshot_take)
    file="$root/group-$group"
    read -r id model state num < "$file"
    [ "$state" = Running ] && [ "$#" = 2 ] && [ "$1" = --auto_suspend ]
    case "$2" in --snapshot_path=/*) dest=${2#*=};; *) exit 27;; esac
    [ ! -e "$dest" ] && [ -d "${dest%/*}" ]
    if [ -f "$root/fail-snapshot-take" ]; then echo "snapshot failed" >&2; exit 1; fi
    mkdir -p "$dest/assembly"
    echo '{}' > "$dest/assembly/cuttlefish_config.json"
    printf '%s\n' "$num" > "$dest/num"
    # --auto_suspend stops the guest while the snapshot is written
    echo 8 > "$root/clock-$num";;
stop)
    file="$root/group-$group"
    read -r id model state num < "$file"
    printf '%s %s Stopped %s\n' "$id" "$model" "$num" > "$file"
    # stop-aborts: the device stops, then cvd aborts writing its log (cvd 1.57.15 on the Windows test PC, 14 Dec 2026)
    if [ -f "$root/stop-aborts" ]; then echo "tee_logging.cpp:201] Failed to create log file: OK" >&2; exit 134; fi;;
remove)
    if [ -f "$root/fail-remove" ]; then echo "remove failed" >&2; exit 1; fi
    rm "$root/group-$group";;
fetch)
    dest= build=
    for arg; do
        case "$arg" in
        --target_directory=*) dest=${arg#*=};;
        --default_build=*) build=${arg#*=};;
        *) exit 21;;
        esac
    done
    [ -n "$dest" ] && [ -n "$build" ]
    echo "Downloading host package"
    echo "Downloading image 50%" >&2
    mkdir -p "$dest/bin"
    touch "$dest/bin/launch_cvd"
    chmod +x "$dest/bin/launch_cvd"
    printf '%s' "$build" > "$dest/boot.img"
    if [ -f "$root/fail-fetch" ]; then echo "network failure" >&2; exit 1; fi;;
*) exit 22;;
esac
