package jqf

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

// Benchmarks for CompiledFilter.Apply, covering the filter shapes called out
// in jqf-spec.md §10. Run with:
//
//	go test -run '^$' -bench . -benchmem ./...

func mustCompile(b *testing.B, expr string) CompiledFilter {
	b.Helper()
	f, err := Parse(expr)
	if err != nil {
		b.Fatalf("Parse(%q) failed: %v", expr, err)
	}
	return Compile(*f)
}

const docFlat = `{
	"age": 30,
	"name": "Alice",
	"status": "active",
	"active": true,
	"deleted_at": null,
	"roles": ["member", "admin"],
	"description": "search this text for matches"
}`

const docNested = `{
	"user": {
		"id": 42,
		"email": "admin@example.com",
		"profile": {
			"avatar": "https://example.com/a.png",
			"bio": "loves go",
			"address": {
				"city": "Paris",
				"zip": "75001",
				"country": "FR"
			}
		}
	},
	"status": "active",
	"age": 30
}`

const docOrders = `{
	"orders": [
		{"price": 10, "tags": ["sale", "clearance"]},
		{"price": 25, "tags": ["new"]},
		{"price": 150, "tags": ["sale", "limited"]},
		{"price": 5, "tags": []},
		{"price": 80, "tags": ["bulk"]}
	],
	"customer": {"name": "Bob", "vip": false}
}`

func docOrdersLarge() string {
	var s strings.Builder
	s.WriteString(`{"orders":[`)
	for i := range 500 {
		if i > 0 {
			s.WriteString(",")
		}
		price := 10 + (i % 200)
		fmt.Fprintf(&s, `{"price":%d,"tags":["t%d"]}`, price, i%7)
	}
	s.WriteString(`],"customer":{"name":"Bob","vip":false}}`)
	return s.String()
}

func benchApply(b *testing.B, cf CompiledFilter, doc string) {
	b.Helper()
	root := gjson.Parse(doc)
	b.ResetTimer()
	b.ReportAllocs()
	for range b.N {
		cf.Apply(root, EvalContext{Now: time.Now()})
	}
}

func BenchmarkApply_SingleComparison(b *testing.B) {
	cf := mustCompile(b, `age > 30`)
	benchApply(b, cf, docFlat)
}

func BenchmarkApply_SingleEquality(b *testing.B) {
	cf := mustCompile(b, `status = "active"`)
	benchApply(b, cf, docFlat)
}

func BenchmarkApply_SinglePresent(b *testing.B) {
	cf := mustCompile(b, `deleted_at not present`)
	benchApply(b, cf, docFlat)
}

func BenchmarkApply_SingleStringPattern(b *testing.B) {
	cf := mustCompile(b, `description contains "text"`)
	benchApply(b, cf, docFlat)
}

func BenchmarkApply_FlatANDChain_3(b *testing.B) {
	cf := mustCompile(b, `age >= 18 AND status = "active" AND active = true`)
	benchApply(b, cf, docFlat)
}

func BenchmarkApply_FlatANDChain_7(b *testing.B) {
	cf := mustCompile(b, `age >= 18 AND age <= 65 AND name != "Bot" AND active = true AND deleted_at not present AND roles includes "member" AND roles not includes "banned"`)
	benchApply(b, cf, docFlat)
}

func BenchmarkApply_NestedSingleField(b *testing.B) {
	cf := mustCompile(b, `user.profile.address.city = "Paris"`)
	benchApply(b, cf, docNested)
}

func BenchmarkApply_NestedSharedPrefix_3(b *testing.B) {
	cf := mustCompile(b, `user.profile.address.city = "Paris" AND user.profile.address.zip = "75001" AND user.profile.address.country = "FR"`)
	benchApply(b, cf, docNested)
}

func BenchmarkApply_NestedSharedPrefix_Mixed(b *testing.B) {
	cf := mustCompile(b, `user.profile.avatar present AND user.profile.bio contains "go" AND user.profile.address.city = "Paris" AND user.email ends "@example.com"`)
	benchApply(b, cf, docNested)
}

func BenchmarkApply_FanOutComparison_Small(b *testing.B) {
	cf := mustCompile(b, `orders[].price > 100`)
	benchApply(b, cf, docOrders)
}

func BenchmarkApply_FanOutComparison_Large(b *testing.B) {
	cf := mustCompile(b, `orders[].price > 1000000`)
	benchApply(b, cf, docOrdersLarge())
}

func BenchmarkApply_FanOutNotIncludes_Small(b *testing.B) {
	cf := mustCompile(b, `orders[].tags not includes "sale"`)
	benchApply(b, cf, docOrders)
}

func BenchmarkApply_Includes_Found(b *testing.B) {
	cf := mustCompile(b, `roles includes "admin"`)
	benchApply(b, cf, docFlat)
}

func BenchmarkApply_NotIncludes_NotFound(b *testing.B) {
	cf := mustCompile(b, `roles not includes "banned"`)
	benchApply(b, cf, docFlat)
}

func BenchmarkApply_SpecKitchenSink(b *testing.B) {
	cf := mustCompile(b, `age >= 18 AND age <= 65 AND name != "Bot" AND active = true AND deleted_at not present AND roles includes "member" AND roles not includes "banned"`)
	benchApply(b, cf, docFlat)
}

func BenchmarkApply_SpecORGroups(b *testing.B) {
	cf := mustCompile(b, `(status = "active" OR status = "pending") AND age > 18`)
	benchApply(b, cf, docFlat)
}

func BenchmarkApply_SpecNestedORGroups(b *testing.B) {
	cf := mustCompile(b, `(age > 18 AND user.profile.address.city = "Paris") OR (age > 21 AND user.profile.address.city = "London") OR (age > 25 AND user.profile.address.city = "Berlin")`)
	benchApply(b, cf, docNested)
}

func BenchmarkApply_Realistic_Large(b *testing.B) {
	cf := mustCompile(b, `user.profile.address.city = "Paris" AND user.profile.address.country = "FR" AND user.email starts "admin" AND user.email ends "@example.com" AND status = "active" AND age >= 18`)
	benchApply(b, cf, docNested)
}
