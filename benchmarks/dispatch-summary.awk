# Usage: awk -f benchmarks/dispatch-summary.awk benchmarks/dispatch.csv
# Only pair the two default routers in the current build. The logging
# benchmarks compare different loggers and have no OmniFlux handler pair.
BEGIN { FS = "," }
NR == 1 && $0 != "suite,version,module,benchmark,cpu,round,iterations,ns/op,B/op,allocs/op" { invalid = 1 }
$2 == "final" && $3 == "benchmarks" && $4 ~ /\/(OmniFlux|Gin)$/ && $4 !~ /^BenchmarkAccess\// {
    key = $4
    sub(/\/(OmniFlux|Gin)$/, "", key)
    if (!(key in cpu)) {
        cases[++n] = key
        cpu[key] = $5
    }
    if (cpu[key] != $5 || $6 !~ /^[1-6]$/ || seen[$4, $6]++ || NF != 10 ||
        $5 !~ /^[1-9][0-9]*$/ || $7 !~ /^[1-9][0-9]*$/ || $8 <= 0 ||
        $8 !~ /^[0-9]+([.][0-9]+)?$/ || $9 !~ /^[0-9]+$/ || $10 !~ /^[0-9]+$/) invalid = 1
    count[$4]++
    for (col = 8; col <= 10; col++) {
        # Insert into the sorted, six-element sample for this metric.
        j = count[$4]
        while (j > 1 && sample[$4, col, j-1] > $col+0) {
            sample[$4, col, j] = sample[$4, col, j-1]
            j--
        }
        sample[$4, col, j] = $col+0
    }
}
function median(name, col) {
    return (sample[name, col, 3] + sample[name, col, 4]) / 2
}
END {
    for (i = 1; i <= n; i++) {
        if (count[cases[i] "/OmniFlux"] != 6 || count[cases[i] "/Gin"] != 6) invalid = 1
    }
    if (!n || invalid) {
        print "Expected six distinct rounds per default handler with matching CPU counts." > "/dev/stderr"
        exit 1
    }
    print "benchmark,cpu,flux_ns,gin_ns,gin_ns/flux_ns,flux_bytes,gin_bytes,flux_allocs,gin_allocs"
    for (i = 1; i <= n; i++) {
        a = cases[i] "/OmniFlux"
        b = cases[i] "/Gin"
        ratio = median(b, 8) / median(a, 8)
        printf "%s,%d,%.3f,%.3f,%.2f,%.1f,%.1f,%.1f,%.1f\n",
            cases[i], cpu[cases[i]], median(a, 8), median(b, 8), ratio,
            median(a, 9), median(b, 9), median(a, 10), median(b, 10)
        if (ratio >= 100) hits++
    }
    printf "At least 100x on median ns/op: %d of %d comparisons\n", hits, n > "/dev/stderr"
}
