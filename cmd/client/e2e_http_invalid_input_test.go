package main

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestInvalidInput(t *testing.T) {
	t.Parallel()

	const value = `{"n":1}`

	reVerify := map[string]string{"X-RE-VERIFY-LATEST": "maybe"}
	filter := url.PathEscape("n = 1")
	// cbor of {1: "a", 2: "x"}, which are the start key and the snapshot id
	freezeToken := base64.RawURLEncoding.EncodeToString([]byte("\xa2\x01\x61a\x02\x61x"))

	for _, tc := range []struct {
		name     string
		method   string
		url      string
		body     string
		headers  map[string]string
		expected string
	}{
		// keys
		{"get no keys", "GET", "/kvs/get", "", nil, "at least 1 key"},
		{"get duplicate", "GET", "/kvs/get?a=b&a=b", "", nil, "duplicate key"},
		{"get empty key", "GET", "/kvs/get?a=", "", nil, "invalid key"},
		{"get long key", "GET", "/kvs/get/a/" + strings.Repeat("k", 10_241), "", nil, "invalid key length"},
		{"get long keyspace", "GET", "/kvs/get/" + strings.Repeat("k", 1_025) + "/a", "", nil, "invalid keyspace length"},
		{"get body empty", "POST", "/kvs/get", "[]", nil, "at least 1 key"},
		{"get body malformed", "POST", "/kvs/get", "[{", nil, ""},
		{"get body no keyspace", "POST", "/kvs/get", `[{"key":"a"}]`, nil, "invalid keyspace"},
		{"exist no keys", "GET", "/kvs/exist", "", nil, "at least 1 key"},
		{"exist body empty", "POST", "/kvs/exist", "[]", nil, "at least 1 key"},
		{"exist body malformed", "POST", "/kvs/exist", "[{", nil, ""},

		// re-verify
		{"get key re-verify", "GET", "/kvs/get/a/b", "", reVerify, "must be a boolean"},
		{"get query re-verify", "GET", "/kvs/get?a=b", "", reVerify, "must be a boolean"},
		{"get body re-verify", "POST", "/kvs/get", `[{"keyspace":"a","key":"b"}]`, reVerify, "must be a boolean"},
		{"exist query re-verify", "GET", "/kvs/exist?a=b", "", reVerify, "must be a boolean"},
		{"exist body re-verify", "POST", "/kvs/exist", `[{"keyspace":"a","key":"b"}]`, reVerify, "must be a boolean"},
		{"explain re-verify", "GET", "/kvs/explain/" + filter + "/a/b", "", reVerify, "must be a boolean"},
		{"keyspaces re-verify", "GET", "/keyspaces", "", reVerify, "must be a boolean"},

		{"list limit", "GET", "/kvs/list/a?limit=abc", "", nil, "invalid syntax"},
		{"list negative limit", "GET", "/kvs/list/a?limit=-1", "", nil, "invalid syntax"},
		{"list snapshot", "GET", "/kvs/list/a?snapshot=abc", "", nil, "snapshot must be one of read, freeze"},
		{"list token", "GET", "/kvs/list/a?continuation-token=abc", "", nil, "parsing continuation token"},
		{"list token freeze", "GET", "/kvs/list/a?snapshot=freeze&continuation-token=" + freezeToken, "", nil, "invalid snapshot"},
		{"list filter", "GET", "/kvs/list/a?filter=" + url.QueryEscape("age >"), "", nil, "parsing filter"},

		{"explain filter", "GET", "/kvs/explain/" + url.PathEscape("age >") + "/a/b", "", nil, ""},
		{"explain query filter", "GET", "/kvs/explain/" + url.PathEscape("age >") + "?a=b", "", nil, ""},
		{"explain no keys", "GET", "/kvs/explain/" + filter, "", nil, "at least 1 key"},
		{"explain body malformed", "POST", "/kvs/explain/" + filter, "[{", nil, ""},
		{"explain pretty", "GET", "/kvs/explain/" + filter + "/a/b", "", map[string]string{"X-PRETTY": "maybe"}, "must be a boolean"},

		{"set no value", "POST", "/kvs/set/a/b", "", nil, "invalid value"},
		{"set malformed", "POST", "/kvs/set/a/b", `{"n":`, nil, "invalid value"},
		{"set not an object", "POST", "/kvs/set/a/b", `[1]`, nil, "invalid value"},
		{"set delete", "POST", "/kvs/set/a/b?delete=maybe", "", nil, "must be a boolean"},
		{"set delete with value", "POST", "/kvs/set/a/b?delete=true", value, nil, "value must not be set"},
		{"set delete new", "POST", "/kvs/set/a/b?delete=true&expect-version=0", "", nil, "must be greater than zero"},
		{"set delete expires", "POST", "/kvs/set/a/b?delete=true&expires-at=%2B5", "", nil, "expires at must not be set"},
		{"set expect-version", "POST", "/kvs/set/a/b?expect-version=abc", value, nil, "invalid syntax"},
		{"set expect-precondition", "POST", "/kvs/set/a/b?expect-precondition=age", value, nil, "parsing expect-precondition"},
		{"set expect-precondition empty", "POST", "/kvs/set/a/b?expect-precondition=", value, nil, "parsing expect-precondition"},
		{"set expect-precondition and expect-version", "POST", "/kvs/set/a/b?expect-version=1&expect-precondition=" + filter, value, nil, "not both"},
		{"set body expected_precondition", "POST", "/kvs/set", `[{"keyspace":"a","key":"b","value":{},"expected_precondition":""}]`, nil, "parsing expected precondition"},
		{"set empty expect-version", "POST", "/kvs/set/a/b?expect-version=", value, nil, "expect-version must not be empty"},
		{"set empty expires-at", "POST", "/kvs/set/a/b?expires-at=", value, nil, "expires-at must not be empty"},
		{"set expires-at", "POST", "/kvs/set/a/b?expires-at=tomorrow", value, nil, "expires-at time"},
		{"set expires-at not utc", "POST", "/kvs/set/a/b?expires-at=" + url.QueryEscape("2100-01-01T00:00:00+02:00"), value, nil, "must be in UTC"},
		{"set expires-at ttl", "POST", "/kvs/set/a/b?expires-at=%2Babc", value, nil, "must be an integer"},
		{"set expires-at zero ttl", "POST", "/kvs/set/a/b?expires-at=%2B0", value, nil, "ttl must be bigger than 0"},
		{"set batch", "POST", "/kvs/set/a/b", value, map[string]string{"X-BATCH": "maybe"}, "must be a boolean"},
		{"set body empty", "POST", "/kvs/set", "[]", nil, "at least one key"},
		{"set body malformed", "POST", "/kvs/set", "[{", nil, ""},
		{"set body duplicate", "POST", "/kvs/set", `[{"keyspace":"a","key":"b","value":{}},{"keyspace":"a","key":"b","value":{}}]`, nil, "duplicate key"},
		{"set body expires_at", "POST", "/kvs/set", `[{"keyspace":"a","key":"b","value":{},"expires_at":{}}]`, nil, "time or ttl is required"},
		{"set body expires_at both", "POST", "/kvs/set", `[{"keyspace":"a","key":"b","value":{},"expires_at":{"time":"2100-01-01T00:00:00Z","ttl":5}}]`, nil, "either time or ttl must be specified"},

		{"transact malformed", "POST", "/kvs/transact", "{", nil, ""},
		{"transact array", "POST", "/kvs/transact", "[]", nil, ""},
		{"transact empty", "POST", "/kvs/transact", "{}", nil, "at least one check"},
		{"transact no checks", "POST", "/kvs/transact", `{"checks":[],"writes":[{"keyspace":"a","key":"b","value":{}}]}`, nil, "at least one check"},
		{"transact no writes", "POST", "/kvs/transact", `{"checks":[{"keyspace":"a","key":"b","must_exist":true}]}`, nil, "at least one write"},
		{"transact no condition", "POST", "/kvs/transact", `{"checks":[{"keyspace":"a","key":"b"}],"writes":[{"keyspace":"a","key":"b","value":{}}]}`, nil, "exactly one of"},
		{"transact must_exist false", "POST", "/kvs/transact", `{"checks":[{"keyspace":"a","key":"b","must_exist":false}],"writes":[{"keyspace":"a","key":"b","value":{}}]}`, nil, "exactly one of"},
		{"transact two conditions", "POST", "/kvs/transact", `{"checks":[{"keyspace":"a","key":"b","must_exist":true,"expected_version":0}],"writes":[{"keyspace":"a","key":"b","value":{}}]}`, nil, "exactly one of"},
		{"transact expected_precondition", "POST", "/kvs/transact", `{"checks":[{"keyspace":"a","key":"b","expected_precondition":""}],"writes":[{"keyspace":"a","key":"b","value":{}}]}`, nil, "parsing expected precondition"},
		{"transact no value", "POST", "/kvs/transact", `{"checks":[{"keyspace":"a","key":"b","must_exist":true}],"writes":[{"keyspace":"a","key":"b"}]}`, nil, "invalid value"},
		{"transact delete new", "POST", "/kvs/transact", `{"checks":[{"keyspace":"a","key":"b","expected_version":0}],"writes":[{"keyspace":"a","key":"b","is_deleted":true}]}`, nil, "must be greater than zero"},

		{"transact patch and write", "POST", "/kvs/transact", `{"checks":[{"keyspace":"a","key":"b","must_exist":true}],"writes":[{"keyspace":"a","key":"b","value":{}}],"patches":[{"keyspace":"a","key":"b","ops":[{"op":"remove","path":"a"}]}]}`, nil, "either written or patched"},
		{"transact patch path", "POST", "/kvs/transact", `{"checks":[{"keyspace":"a","key":"b","must_exist":true}],"patches":[{"keyspace":"a","key":"b","ops":[{"op":"remove","path":"a[]"}]}]}`, nil, "invalid path of operation 0"},
		{"transact return values", "POST", "/kvs/transact", `{}`, map[string]string{"X-RETURN-VALUES": "maybe"}, "X-RETURN-VALUES must be a boolean"},

		{"patch malformed", "PATCH", "/kvs/patch/a/b", "[", nil, ""},
		{"patch no body", "PATCH", "/kvs/patch/a/b", "", nil, "at least one operation"},
		{"patch no operations", "PATCH", "/kvs/patch/a/b", "[]", nil, "at least one operation"},
		{"patch no op", "PATCH", "/kvs/patch/a/b", `[{"path":"a","value":1}]`, nil, "op must be specified"},
		{"patch unknown op", "PATCH", "/kvs/patch/a/b", `[{"op":"append","path":"a","value":1}]`, nil, "unknown op"},
		{"patch no value", "PATCH", "/kvs/patch/a/b", `[{"op":"set","path":"a"}]`, nil, "value must be specified"},
		{"patch increment null", "PATCH", "/kvs/patch/a/b", `[{"op":"increment","path":"a","value":null}]`, nil, "must be a number"},
		{"patch path", "PATCH", "/kvs/patch/a/b", `[{"op":"set","path":"/a/b","value":1}]`, nil, "invalid path of operation 0"},
		{"patch empty expect-version", "PATCH", "/kvs/patch/a/b?expect-version", `[{"op":"remove","path":"a"}]`, nil, "expect-version must not be empty"},
		{"patch expect-version", "PATCH", "/kvs/patch/a/b?expect-version=x", `[{"op":"remove","path":"a"}]`, nil, "expect-version"},
		{"patch expect-precondition", "PATCH", "/kvs/patch/a/b?expect-precondition=", `[{"op":"remove","path":"a"}]`, nil, "parsing expect-precondition"},
		{"patch body malformed", "PATCH", "/kvs/patch", "{", nil, ""},
		{"patch body empty", "PATCH", "/kvs/patch", "[]", nil, "at least one patch"},
		{"patch body duplicate", "PATCH", "/kvs/patch", `[{"keyspace":"a","key":"b","ops":[{"op":"remove","path":"a"}]},{"keyspace":"a","key":"b","ops":[{"op":"remove","path":"a"}]}]`, nil, "duplicate key"},
		{"patch body expected_precondition", "PATCH", "/kvs/patch", `[{"keyspace":"a","key":"b","expected_precondition":"","ops":[{"op":"remove","path":"a"}]}]`, nil, "parsing expected precondition"},

		// watch, the error is returned instead of a stream
		{"watch duplicate", "GET", "/kvs/watch?a=b&a=b", "", nil, "duplicate key"},
		{"watch filter", "GET", "/kvs/watch/a?filter=" + url.QueryEscape("age >"), "", nil, "parsing filter"},
		// filter is a keyspace like any other, so an empty value is an empty key
		{"watch keyspace named filter", "GET", "/kvs/watch?filter=", "", nil, "invalid key: must not be empty"},
		{"watch include initial malformed", "GET", "/kvs/watch?a=b", "", map[string]string{"X-INCLUDE-INITIAL": "maybe"}, "parsing X-INCLUDE-INITIAL header"},
		{"watch include initial all", "GET", "/kvs/watch", "", map[string]string{"X-INCLUDE-INITIAL": "true"}, "initial values require keys"},
		{"watch include initial keyspace", "GET", "/kvs/watch/a", "", map[string]string{"X-INCLUDE-INITIAL": "true"}, "initial values cannot be combined with the keyspace filter"},
		{"watch include initial filter", "GET", "/kvs/watch/a?filter=" + url.QueryEscape("age >= 30"), "", map[string]string{"X-INCLUDE-INITIAL": "true"}, "initial values cannot be combined with the keyspace filter"},
		{"watch snapshot", "GET", "/kvs/watch?a=b", "", map[string]string{"X-SNAPSHOT": "unknown"}, "parsing X-SNAPSHOT header: invalid snapshot"},

		// others
		{"snapshot", "DELETE", "/snapshot/unknown", "", nil, "invalid snapshot"},
		{"settings malformed", "PATCH", "/database/settings", "{", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireError(t, newRequest(t, firstInstance, tc.method, tc.url, []byte(tc.body), tc.headers), http.StatusBadRequest, tc.expected)
		})
	}
}
