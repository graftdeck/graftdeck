#!/bin/sh
set -eu
root=${FAKE_ANDROID_ROOT:?}
printf '%s\n' "emulator $*" >> "$root/calls"
test "$ANDROID_SDK_ROOT" = "$ANDROID_HOME"
test "$0" = "$ANDROID_SDK_ROOT/emulator/emulator"
test "$1" = -avd
name=$2
shift 2
avd="$ANDROID_AVD_HOME/$name.avd"
test -s "$ANDROID_AVD_HOME/$name.ini"
test -s "$avd/config.ini"
test "$1 $2 $3 $4 $5 $6" = '-no-window -no-audio -no-boot-anim -no-snapshot -wipe-data -gpu'
test "$8" = -port
port=$9
if [ -e "$root/fail-start" ]; then echo 'fake emulator cannot start'; exit 31; fi
file="$root/emu-$port"
test ! -e "$file"
printf '%s\n' "$avd" > "$root/.launch-$port"
mv "$root/.launch-$port" "$file"
while [ -e "$file" ]; do sleep 0.02; done
