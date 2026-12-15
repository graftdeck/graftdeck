#!/bin/sh
set -eu
case "$1" in
    --version) cat "$WDA_FIXTURE/version";;
    dev)
        [ "$*" = "dev env" ]
        echo 'export WDA_DEV_ENV=loaded'
        ;;
    tool)
        [ "$WDA_DEV_ENV" = loaded ]
        [ "$2 $3 $4 $5 $6" = "xcodebuild -project WebDriverAgent.xcodeproj -scheme WebDriverAgentRunner" ]
        [ "$7 $8 $9" = "-destination generic/platform=iOS Simulator -derivedDataPath" ]
        [ "${11} ${12}" = "CODE_SIGNING_ALLOWED=NO build-for-testing" ]
        [ ! -f unused.js ]
        printf '%s\n' "$*" >> "$WDA_FIXTURE/builds"
        sleep 0.2
        cp WebDriverAgent.xcodeproj/xcshareddata/xcschemes/WebDriverAgentRunner.xcscheme "$WDA_FIXTURE/built.xcscheme"
        mkdir -p "${10}/Build/Products/Debug-iphonesimulator/WebDriverAgentRunner-Runner.app/PlugIns/WebDriverAgentRunner.xctest"
        ;;
    test)
        [ "$3 $5 $7 $8 $9 ${10}" = "--xctestrun --out --parallel-workers 1 --timeout 86400" ]
        cp "$4" "$WDA_FIXTURE/$2.xctestrun"
        printf '%s\n' "$4" > "$WDA_FIXTURE/$2.plan"
        printf '%s\n' "$$" > "$WDA_FIXTURE/$2.pid"
        exec sleep 20
        ;;
    --phone)
        case "$3" in
            install) test -d "$4";;
            terminate) printf '%s %s\n' "$2" "$4" >> "$WDA_FIXTURE/terminate";;
            privacy) printf '%s %s %s %s\n' "$2" "$4" "$5" "$6" >> "$WDA_FIXTURE/privacy";;
            *) exit 2;;
        esac
        ;;
    *) exit 2;;
esac
