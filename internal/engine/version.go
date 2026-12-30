package engine

import (
	"cmp"
	"regexp"
	"strings"
)

var chunkRe = regexp.MustCompile(`[0-9]+|[^0-9]+`)

// naturalCompare compares digit runs as numbers, so 1.10 is newer than 1.9.
func naturalCompare(a, b string) int {
	x, y := chunkRe.FindAllString(a, -1), chunkRe.FindAllString(b, -1)
	for i := 0; i < len(x) && i < len(y); i++ {
		p, q := x[i], y[i]
		if p[0] >= '0' && p[0] <= '9' && q[0] >= '0' && q[0] <= '9' {
			p, q = strings.TrimLeft(p, "0"), strings.TrimLeft(q, "0")
			if c := cmp.Compare(len(p), len(q)); c != 0 {
				return c
			}
		}
		if c := strings.Compare(p, q); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(x), len(y))
}

// compareVersions orders tag names like versions: v1.2.0-rc1 < v1.2.0 < v1.10.0.
func compareVersions(a, b string) int {
	av, apre, aok := strings.Cut(a, "-")
	bv, bpre, bok := strings.Cut(b, "-")
	if c := naturalCompare(av, bv); c != 0 {
		return c
	}
	switch {
	case aok && !bok:
		return -1
	case !aok && bok:
		return 1
	}
	return naturalCompare(apre, bpre)
}
