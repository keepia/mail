package password

import (
	"bytes"
	"fmt"
	"testing"
)

// BenchmarkHash measures one newly generated current Argon2id hash.
func BenchmarkHash(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Hash(testPassword); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkVerifyBounds runs the REAL public verifier at each family's maximum
// accepted parameters, salt and digest lengths, for short, bcrypt-boundary and
// maximum-length input. Fixture generation is outside the measured interval.
// Run natively with GOMAXPROCS=2, -benchtime=3x -count=1 -benchmem. ns/op measures
// elapsed shared-host time; report process CPU separately where available.
func BenchmarkVerifyBounds(b *testing.B) {
	for _, scheme := range verifySchemes {
		for _, size := range []int{1, 72, MaxVerifyBytes} {
			b.Run(fmt.Sprintf("%s/bytes%d", scheme, size), func(b *testing.B) {
				pw := bytes.Repeat([]byte{'x'}, size)
				stored := generatedHash(b, scheme, pw, true)
				b.ReportAllocs()
				b.ResetTimer()
				cpuStart := benchmarkCPU()
				for b.Loop() {
					if good, err := Verify(stored, pw); err != nil || !good {
						b.Fatalf("verifier failed: %v", err)
					}
				}
				if used := benchmarkCPU() - cpuStart; used > 0 {
					b.ReportMetric(used/float64(b.N), "cpu-ns/op")
				}
			})
		}
	}
}
