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
        printf '%s{"group_name":"%s","instances":[{"instance_name":"%s","status":"%s","adb_port":%s}]}' "$comma" "$id" "$model" "$state" "$port"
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
    printf '%s %s Running %s\n' "$id" "$model" "$num" > "$file";;
stop)
    file="$root/group-$group"
    read -r id model state num < "$file"
    printf '%s %s Stopped %s\n' "$id" "$model" "$num" > "$file";;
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
