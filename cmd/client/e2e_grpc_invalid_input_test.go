package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
)

func TestGrpc_InvalidInput(t *testing.T) {
	t.Parallel()

	client := newGrpcClient(t, firstInstance)
	value := []byte(`{"n":1}`)
	duplicate := []*morodbv1.Key{{Keyspace: "a", Key: "b"}, {Keyspace: "a", Key: "b"}}

	get := func(keys ...*morodbv1.Key) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			_, err := client.GetKVs(ctx, &morodbv1.GetKVsRequest{Keys: keys})
			return err
		}
	}
	exist := func(keys ...*morodbv1.Key) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			_, err := client.ExistKVs(ctx, &morodbv1.ExistKVsRequest{Keys: keys})
			return err
		}
	}
	explain := func(filter string, keys ...*morodbv1.Key) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			_, err := client.ExplainFilterKVs(ctx, &morodbv1.ExplainFilterKVsRequest{Filter: filter, Keys: keys})
			return err
		}
	}
	set := func(values ...*morodbv1.KVSet) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			_, err := client.SetKVs(ctx, &morodbv1.SetKVsRequest{Values: values})
			return err
		}
	}
	transact := func(check *morodbv1.KVCheck, writes ...*morodbv1.KVWrite) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			req := &morodbv1.TransactKVsRequest{Writes: writes}
			if check != nil {
				check.Keyspace, check.Key = "a", "b"
				req.Checks = []*morodbv1.KVCheck{check}
			}
			_, err := client.TransactKVs(ctx, req)
			return err
		}
	}
	mustExist := func() *morodbv1.KVCheck {
		return &morodbv1.KVCheck{Expected: &morodbv1.KVCheck_MustExist{MustExist: true}}
	}
	write := &morodbv1.KVWrite{Keyspace: "a", Key: "b", Change: &morodbv1.KVWrite_Value{Value: value}}
	list := func(req *morodbv1.ListKVsRequest) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			stream, err := client.ListKVs(ctx, req)
			if err != nil {
				return err
			}
			_, err = stream.Recv()
			return err
		}
	}
	watch := func(req *morodbv1.WatchKVsRequest) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			stream, err := client.WatchKVs(ctx, req)
			if err != nil {
				return err
			}
			_, err = stream.Recv()
			return err
		}
	}
	watchKeys := func(filter *string, keys ...*morodbv1.Key) func(ctx context.Context) error {
		return watch(&morodbv1.WatchKVsRequest{
			Target: &morodbv1.WatchKVsRequest_Keys{Keys: &morodbv1.WatchKeys{Keys: keys}},
			Filter: filter,
		})
	}
	patch := func(patches ...*morodbv1.KVPatch) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			_, err := client.PatchKVs(ctx, &morodbv1.PatchKVsRequest{Patches: patches})
			return err
		}
	}
	patchOps := func(ops ...*morodbv1.PatchOp) func(ctx context.Context) error {
		return patch(&morodbv1.KVPatch{Keyspace: "a", Key: "b", Ops: ops})
	}
	transactPatch := func(patches ...*morodbv1.KVPatchWrite) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			check := mustExist()
			check.Keyspace, check.Key = "a", "c"
			_, err := client.TransactKVs(ctx, &morodbv1.TransactKVsRequest{Checks: []*morodbv1.KVCheck{check}, Patches: patches})
			return err
		}
	}
	for _, tc := range []struct {
		name     string
		call     func(ctx context.Context) error
		expected string
	}{
		// keys
		{"get no keys", get(), "at least 1 key"},
		{"get duplicate", get(duplicate...), "duplicate key"},
		{"get no keyspace", get(&morodbv1.Key{Key: "a"}), "invalid keyspace"},
		{"get no key", get(&morodbv1.Key{Keyspace: "a"}), "invalid key"},
		{"get long keyspace", get(&morodbv1.Key{Keyspace: strings.Repeat("k", 1_025), Key: "a"}), "invalid keyspace length"},
		{"get long key", get(&morodbv1.Key{Keyspace: "a", Key: strings.Repeat("k", 10_241)}), "invalid key length"},
		{"get too many keys", get(make([]*morodbv1.Key, 10_241)...), "at most"},
		{"exist no keys", exist(), "at least 1 key"},
		{"exist duplicate", exist(duplicate...), "duplicate key"},

		{"list no keyspace", list(&morodbv1.ListKVsRequest{}), "invalid keyspace"},
		{"list empty start key", list(&morodbv1.ListKVsRequest{Keyspace: "a", StartKey: new("")}), "invalid key"},
		{"list filter", list(&morodbv1.ListKVsRequest{Keyspace: "a", Filter: new("age >")}), "invalid filter"},
		{"list snapshot mode", list(&morodbv1.ListKVsRequest{Keyspace: "a", SnapshotMode: 9}), "unknown snapshot_mode"},
		{"list token", list(&morodbv1.ListKVsRequest{Keyspace: "a", ContinuationToken: new("abc")}), "parsing continuation token"},
		{"list token and start key", list(&morodbv1.ListKVsRequest{Keyspace: "a", StartKey: new("a"), ContinuationToken: new("abc")}), "cannot be combined"},

		{"explain filter", explain("age >", duplicate[0]), "invalid filter"},
		{"explain no keys", explain("n = 1"), "at least 1 key"},

		{"set no values", set(), "at least one key"},
		{"set no change", set(&morodbv1.KVSet{Keyspace: "a", Key: "b"}), "either value or is_deleted"},
		{"set empty value", set(&morodbv1.KVSet{Keyspace: "a", Key: "b", Change: &morodbv1.KVSet_Value{}}), "invalid value"},
		{"set malformed", set(&morodbv1.KVSet{Keyspace: "a", Key: "b", Change: &morodbv1.KVSet_Value{Value: []byte(`{"n":`)}}), "invalid value"},
		{"set not an object", set(&morodbv1.KVSet{Keyspace: "a", Key: "b", Change: &morodbv1.KVSet_Value{Value: []byte(`[1]`)}}), "invalid value"},
		{"set duplicate", set(&morodbv1.KVSet{Keyspace: "a", Key: "b", Change: &morodbv1.KVSet_Value{Value: value}}, &morodbv1.KVSet{Keyspace: "a", Key: "b", Change: &morodbv1.KVSet_Value{Value: value}}), "duplicate key"},
		{"set is_deleted false", set(&morodbv1.KVSet{Keyspace: "a", Key: "b", Change: &morodbv1.KVSet_IsDeleted{}}), "is_deleted must be true"},
		{"set delete new", set(&morodbv1.KVSet{Keyspace: "a", Key: "b", Change: &morodbv1.KVSet_IsDeleted{IsDeleted: true}, Expected: &morodbv1.KVSet_ExpectedVersion{ExpectedVersion: 0}}), "must be greater than zero"},
		{"set delete expires", set(&morodbv1.KVSet{Keyspace: "a", Key: "b", Change: &morodbv1.KVSet_IsDeleted{IsDeleted: true}, Expires: &morodbv1.KVSet_TtlSeconds{TtlSeconds: 5}}), "expires at must not be set"},
		{"set expected_precondition", set(&morodbv1.KVSet{Keyspace: "a", Key: "b", Change: &morodbv1.KVSet_Value{Value: value}, Expected: &morodbv1.KVSet_ExpectedPrecondition{ExpectedPrecondition: "age >"}}), "invalid expected_precondition"},
		{"set expected_precondition empty", set(&morodbv1.KVSet{Keyspace: "a", Key: "b", Change: &morodbv1.KVSet_Value{Value: value}, Expected: &morodbv1.KVSet_ExpectedPrecondition{ExpectedPrecondition: ""}}), "invalid expected_precondition"},
		{"set zero ttl", set(&morodbv1.KVSet{Keyspace: "a", Key: "b", Change: &morodbv1.KVSet_Value{Value: value}, Expires: &morodbv1.KVSet_TtlSeconds{}}), "ttl must be bigger than 0"},
		{"set expires_at", set(&morodbv1.KVSet{Keyspace: "a", Key: "b", Change: &morodbv1.KVSet_Value{Value: value}, Expires: &morodbv1.KVSet_ExpiresAt{
			ExpiresAt: &timestamppb.Timestamp{Nanos: -1},
		}}), "invalid expires_at"},

		{"transact no checks", transact(nil, write), "at least one check"},
		{"transact no writes", transact(mustExist()), "at least one write"},
		{"transact no condition", transact(&morodbv1.KVCheck{}, write), "exactly one of"},
		{"transact must_exist false", transact(&morodbv1.KVCheck{Expected: &morodbv1.KVCheck_MustExist{}}, write), "must_exist must be true"},
		{"transact expected_precondition", transact(&morodbv1.KVCheck{Expected: &morodbv1.KVCheck_ExpectedPrecondition{}}, write), "invalid expected_precondition"},
		{"transact no change", transact(mustExist(), &morodbv1.KVWrite{Keyspace: "a", Key: "b"}), "either value or is_deleted"},
		{"transact is_deleted false", transact(mustExist(), &morodbv1.KVWrite{Keyspace: "a", Key: "b", Change: &morodbv1.KVWrite_IsDeleted{}}), "is_deleted must be true"},
		{"transact duplicate", transact(mustExist(), write, write), "duplicate key"},
		{"transact zero ttl", transact(mustExist(), &morodbv1.KVWrite{
			Keyspace: "a", Key: "b", Change: &morodbv1.KVWrite_Value{Value: value}, Expires: &morodbv1.KVWrite_TtlSeconds{},
		}), "ttl must be bigger than 0"},
		{"transact expires_at", transact(mustExist(), &morodbv1.KVWrite{
			Keyspace: "a", Key: "b", Change: &morodbv1.KVWrite_Value{Value: value},
			Expires: &morodbv1.KVWrite_ExpiresAt{ExpiresAt: &timestamppb.Timestamp{Nanos: -1}},
		}), "invalid expires_at"},

		{"patch no patches", patch(), "at least one patch"},
		{"patch no operations", patch(&morodbv1.KVPatch{Keyspace: "a", Key: "b"}), "at least one operation"},
		{"patch no type", patchOps(&morodbv1.PatchOp{Path: "a", Value: value}), "type must be set for operation 0"},
		{"patch unknown type", patchOps(&morodbv1.PatchOp{Type: 9, Path: "a", Value: value}), "unknown type of operation 0"},
		{"patch no value", patchOps(&morodbv1.PatchOp{Type: morodbv1.PatchOp_TYPE_SET, Path: "a"}), "value must be specified"},
		{"patch amount", patchOps(&morodbv1.PatchOp{Type: morodbv1.PatchOp_TYPE_INCREMENT, Path: "a", Value: value}), "must be a number"},
		{"patch path", patchOps(&morodbv1.PatchOp{Type: morodbv1.PatchOp_TYPE_REMOVE, Path: "a[]"}), "invalid path of operation 0"},
		{"patch expected_precondition", patch(&morodbv1.KVPatch{Expected: &morodbv1.KVPatch_ExpectedPrecondition{}}), "invalid expected_precondition"},
		{"transact patch type", transactPatch(&morodbv1.KVPatchWrite{Keyspace: "a", Key: "b", Ops: []*morodbv1.PatchOp{{Path: "a"}}}), "type must be set"},

		{"watch no keyspace", watch(&morodbv1.WatchKVsRequest{Target: &morodbv1.WatchKVsRequest_Keyspace{}}), "invalid keyspace"},
		{"watch no keys", watchKeys(nil), "keys must not be empty"},
		{"watch duplicate", watchKeys(nil, duplicate...), "duplicate key"},
		{"watch keys with filter", watchKeys(new("n = 1"), duplicate[0]), "value filter must not be specified"},
		{"watch filter", watch(&morodbv1.WatchKVsRequest{Filter: new("age >")}), "invalid filter"},
		{"watch include initial all", watch(&morodbv1.WatchKVsRequest{IncludeInitial: new(true)}), "initial values require keys"},
		{"watch include initial keyspace", watch(&morodbv1.WatchKVsRequest{
			Target:         &morodbv1.WatchKVsRequest_Keyspace{Keyspace: "a"},
			IncludeInitial: new(true),
		}), "initial values cannot be combined with the keyspace filter"},
		{"watch include initial filter", watch(&morodbv1.WatchKVsRequest{
			Filter:         new("age >= 30"),
			IncludeInitial: new(true),
		}), "initial values cannot be combined with the value filter"},

		{"watch snapshot", watch(&morodbv1.WatchKVsRequest{
			Target:   &morodbv1.WatchKVsRequest_Keys{Keys: &morodbv1.WatchKeys{Keys: duplicate[:1]}},
			Snapshot: new("unknown"),
		}), "invalid snapshot"},

		{"remove freeze invalid", func(ctx context.Context) error {
			_, err := client.RemoveSnapshotFreeze(ctx, &morodbv1.RemoveSnapshotFreezeRequest{Snapshot: "unknown"})
			return err
		}, "invalid snapshot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// not parallel, as the connection is closed with the parent test.
			// the timeout is for streams that were wrongly accepted
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			requireGrpcError(t, tc.call(ctx), codes.InvalidArgument, tc.expected)
		})
	}
}
