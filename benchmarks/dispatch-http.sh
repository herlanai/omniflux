#!/bin/sh
# Requires loopback TCP. Pass the output directory printed by dispatch.sh.
set -eu
cd "${1:?pass the output directory from benchmarks/dispatch.sh}"
export GOMAXPROCS=12

echo "Running the isolated HTTP/1.1 comparisons"
OMNIFLUX_ENGINES=1 OMNIFLUX_BUFFER=1 OMNIFLUX_BASELINE="$PWD/bench-base.test" \
    ./bench-final.test -test.run '^TestEngines$' -test.v -test.timeout 20m > dispatch-http.txt

echo "Running the query, conversation and MCP comparisons"
for round in 1 2 3 4 5 6; do
    order='base final'
    if [ "$((round % 2))" = 0 ]; then order='final base'; fi
    for version in $order; do
        echo "round: $round"
        echo "version: $version"
        "./bench-$version.test" -test.run '^$' -test.bench '^Benchmark(QueryHTTP|ChatDedicated|LongChatDedicated)$' \
            -test.cpu 12 -test.benchmem -test.benchtime 500ms -test.count 1
        "./mcp-$version.test" -test.run '^$' -test.bench '^BenchmarkAgent$/(SSE|JSON|Summary)$' \
            -test.cpu 12 -test.benchmem -test.benchtime 500ms -test.count 1
    done
done > dispatch-post.txt
echo "Results in $PWD/dispatch-http.txt and $PWD/dispatch-post.txt"
