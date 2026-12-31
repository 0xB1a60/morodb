package extendedsqlite

import (
	"fmt"
	"strings"

	_ "github.com/mattn/go-sqlite3"
	"github.com/samber/lo"
)

type PragmasBuilder struct {
	values []string
}

func Pragmas() *PragmasBuilder {
	return &PragmasBuilder{
		values: []string{
			"mmap_size=0",
			"page_size=4096",
		},
	}
}

func (pb *PragmasBuilder) ReplayLog() *PragmasBuilder {
	pb.values = append(pb.values,
		"wal_autocheckpoint=0",
		// disable per read checksum verification
		"checksum_verification=OFF",
	)
	return pb
}

func (pb *PragmasBuilder) Build() string {
	pragmas := lo.Map(pb.values, func(item string, _ int) string {
		return fmt.Sprintf("PRAGMA %s", item)
	})
	return strings.Join(pragmas, "; ")
}
