package extendedsqlite

import (
	"fmt"
	"strings"

	_ "github.com/mattn/go-sqlite3"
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
	pragmas := make([]string, 0, len(pb.values))
	for _, value := range pb.values {
		pragmas = append(pragmas, fmt.Sprintf("PRAGMA %s", value))
	}
	return strings.Join(pragmas, "; ")
}
