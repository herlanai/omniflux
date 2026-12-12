#!/bin/sh
# Compare current and optional previous benchmark binaries, alternating order.
# Both binaries must support BenchmarkChatPOST, ChatDedicated and Loopback.
set -eu
current=${1:?provide the benchmark executable from go test -c}
previous=${2:-}
export GOMAXPROCS=12
for round in 1 2 3 4 5; do
    if [ "$((round % 2))" = 1 ]; then
        order="previous current Gin"
    else
        order="Gin current previous"
    fi
    for mode in $order; do
        binary=$current
        engine=OmniFlux
        case "$mode" in
            previous) [ -n "$previous" ] || continue
                      binary=$previous ;;
            Gin) engine=Gin ;;
        esac
        echo "Round $round $mode"
        "$binary" -test.run '^$' -test.bench "^BenchmarkChat(POST|Dedicated)$/^$engine$" -test.benchtime=1s -test.benchmem
        "$binary" -test.run '^$' -test.bench "^BenchmarkLoopback$/^96Clients$/^$engine$" -test.benchtime=1s -test.benchmem
    done
done
