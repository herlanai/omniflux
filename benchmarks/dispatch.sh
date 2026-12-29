#!/bin/sh
# Build a clean baseline and the working tree, then alternate the two.
# Run from the repository root. Keep raw output and binaries for TCP tests.
set -eu

base=$(git rev-parse --verify --end-of-options "${1:-d43a9bb}^{commit}")
out=$(mktemp -d "${TMPDIR:-/tmp}/omniflux.XXXXXXXX")
echo "Output directory $out"
mkdir "$out/base"
git archive --format=tar -o "$out/base.tar" "$base"
tar -xf "$out/base.tar" -C "$out/base"
# Copy only new workloads that use the public APIs in both versions.
cp benchmarks/query_test.go benchmarks/query_http_test.go benchmarks/response_test.go benchmarks/routes_test.go "$out/base/benchmarks/"
cp fastflux/benchmark_test.go "$out/base/fastflux/"

build() {
    version=$1
    (cd "$2" && go version && go test -c -o "$out/core-$version.test" . &&
        go test -c -o "$out/mcp-$version.test" ./mcpflux)
    (cd "$2/fastflux" && go version && go test -c -o "$out/fast-$version.test" .)
    (cd "$2/benchmarks" && go version && go test -c -o "$out/bench-$version.test" .)
}

build base "$out/base"
build final .

run_suite() {
    raw="$out/$2-$version.txt"
    {
        echo "round: $round"
        echo "version: $version"
        "$out/$1-$version.test" -test.run '^$' -test.bench "$4" -test.cpu "$3" \
            -test.benchmem -test.benchtime "${BENCHTIME:-350ms}" -test.count 1
    } >> "$raw"
}

for round in 1 2 3 4 5 6; do
    order='base final'
    if [ "$((round % 2))" = 0 ]; then order='final base'; fi
    for version in $order; do
        echo "Running round $round $version"
        run_suite core compile 1 '^BenchmarkCompile$'
        run_suite fast adapter 1 '^Benchmark(Native|AgentInput)'
        run_suite bench handlers 1 '^Benchmark(Router|NativeMiddleware|Register|Miss|Query|JSONResponse|ChatHandler|LongChatHandler|RejectedInput)$'
        run_suite bench parallel 12 '^Benchmark(ConcurrentJSON|Access)$'
        run_suite mcp local 1 '^BenchmarkAgent$/^Local$'
    done
done

# Keep every sample, including b.N and Go's reported (integer) allocations.
cd "$out"
awk '
    BEGIN {
        OFS = ","
        print "suite,version,module,benchmark,cpu,round,iterations,ns/op,B/op,allocs/op"
    }
    FNR == 1 { split(FILENAME, parts, "-") }
    $1 == "round:" { round = $2 }
    $1 == "version:" { version = $2 }
    $1 == "pkg:" {
        module = $2
        sub(/^github[.]com\/herlanai\/omniflux\/?/, "", module)
        if (module == "") module = "."
    }
    /^Benchmark/ && $4 == "ns/op" && $6 == "B/op" && $8 == "allocs/op" {
        procs = sub(/-12$/, "", $1) ? 12 : 1
        print parts[1], version, module, $1, procs, round, $2, $3, $5, $7
    }
' *-base.txt *-final.txt > dispatch.csv
echo "Samples in $out/dispatch.csv"
