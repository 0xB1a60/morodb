package morodb

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/bytedance/sonic"
)

type User struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Email    string         `json:"email"`
	Roles    []string       `json:"roles"`
	Settings map[string]any `json:"settings"`
}

type Event struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Source    string `json:"source"`
}

type JsonCase struct {
	Name  string
	Value []byte
}

func generateJSONSizes() ([]JsonCase, error) {
	type testCase struct {
		Name string
		Size int
	}

	targets := []testCase{
		{
			Name: "1KB",
			Size: 1024,
		},
		{
			Name: "5KB",
			Size: 5 * 1024,
		},
		{
			Name: "10KB",
			Size: 10 * 1024,
		},
		{
			Name: "100KB",
			Size: 100 * 1024,
		},
		{
			Name: "1MB",
			Size: 1024 * 1024,
		},
		{
			Name: "10MB",
			Size: 10 * 1024 * 1024,
		},
		{
			Name: "16MB",
			// the generator overshoots the target by up to a few records,
			// leave headroom below the 16MB value size limit
			Size: 16*1024*1024 - 4*1024,
		},
	}

	result := make([]JsonCase, 0, len(targets))

	// Targets must be processed smallest-to-largest so we can grow one
	// shared document and snapshot it at each threshold, instead of
	// rebuilding from scratch per target (which redoes all the smaller
	// targets' work as a subset of every larger target's work).
	sorted := make([]testCase, len(targets))
	copy(sorted, targets)

	slices.SortFunc(sorted, func(a, b testCase) int {
		return cmp.Compare(a.Size, b.Size)
	})

	doc := map[string]any{
		"version":     "1.0",
		"generatedAt": time.Now().UTC().Format(time.RFC3339),
		"users":       []User{},
		"events":      []Event{},
		"metrics": map[string]any{
			"requests": 0,
			"errors":   0,
		},
	}

	users := doc["users"].([]User)
	events := doc["events"].([]Event)

	makeRecord := func(i int) (User, Event) {
		u := User{
			ID:    fmt.Sprintf("usr_%06d", i),
			Name:  fmt.Sprintf("User %d", i),
			Email: fmt.Sprintf("user%d@example.com", i),
			Roles: []string{"user", "editor"},
			Settings: map[string]any{
				"theme":         "dark",
				"notifications": true,
				"language":      "en",
			},
		}
		e := Event{
			ID:        fmt.Sprintf("evt_%06d", i),
			Type:      "page_view",
			Timestamp: time.Now().UTC().Format(time.RFC3339),
			Source:    "web",
		}
		return u, e
	}

	// Seed with two records so we can measure bytes-per-record without
	// marshaling the whole (growing) doc on every single append, which
	// is what made this O(n^2) before.
	u0, e0 := makeRecord(0)
	users = append(users, u0)
	events = append(events, e0)
	doc["users"] = users
	doc["events"] = events

	baseline, err := sonic.Marshal(doc)
	if err != nil {
		return nil, err
	}

	u1, e1 := makeRecord(1)
	users = append(users, u1)
	events = append(events, e1)
	doc["users"] = users
	doc["events"] = events

	b, err := sonic.Marshal(doc)
	if err != nil {
		return nil, err
	}

	perRecord := len(b) - len(baseline)
	if perRecord <= 0 {
		perRecord = 1
	}

	i := 2
	for _, target := range sorted {
		for len(b) < target.Size {
			remaining := target.Size - len(b)
			// aim slightly below the remaining size, newer records are a bit larger
			// than the estimate, the following batches close the gap
			batch := max(remaining*99/100/perRecord, 1)
			for range batch {
				u, e := makeRecord(i)
				users = append(users, u)
				events = append(events, e)
				i++
			}
			doc["users"] = users
			doc["events"] = events

			b, err = sonic.Marshal(doc)
			if err != nil {
				return nil, err
			}

			// records grow as their index gets more digits, re-estimate so the
			// next batch does not overshoot the target
			perRecord = max((len(b)-len(baseline))/(len(users)-1), 1)
		}

		result = append(result, JsonCase{
			Name:  target.Name,
			Value: b,
		})
	}

	return result, nil
}
