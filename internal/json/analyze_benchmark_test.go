package json

import (
	"testing"
)

func Benchmark_Analyze(b *testing.B) {
	notIncluded := []byte(`{
  "status": "success",
  "message": "Request completed successfully",
  "data": {
    "id": "usr_8f3a21c9",
    "name": "Alex Johnson",
    "email": "alex.johnson@example.com",
    "role": "user",
    "isActive": true,
    "createdAt": "2025-02-01T14:32:18Z",
    "updatedAt": "2025-02-05T09:11:42Z"
  },
  "meta": {
    "requestId": "req_74c1b92e",
    "timestamp": "2026-02-08T12:00:00Z",
    "version": "v1"
  }
}
`)

	included := []byte(`{
  "status": "success",
  "message": "Request completed successfully",
  "data": {
    "id": "usr_8f3a21c9",
    "name": "Alex Johnson",
    "email": "alex.johnson@example.com",
    "role": "user",
    "isActive": true,
    "createdAt": "2025-02-01T14:32:18Z",
    "updatedAt": "2025-02-05T09:11:42Z"
  },
  "meta": {
    "requestId": "req_74c1b92e",
    "timestamp": "2026-02-08T12:00:00Z",
    "version": "v1"
  },
	"time": {
"morodb_internal": true,
"type": "write_timestamp"
}
}
`)

	b.Run("not_included", func(b *testing.B) {
		b.ResetTimer()
		b.SetBytes(int64(len(notIncluded)))
		b.ReportAllocs()

		for range b.N {
			_, _ = Analyze(notIncluded)
		}
	})

	b.Run("included", func(b *testing.B) {
		b.ResetTimer()
		b.SetBytes(int64(len(included)))
		b.ReportAllocs()

		for range b.N {
			_, _ = Analyze(included)
		}
	})
}
