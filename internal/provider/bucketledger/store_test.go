package bucketledger

import (
	"strings"
	"sync"
	"testing"

	"github.com/Jaws-Platform/core/internal/testutil/dynamotest"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/Jaws-Platform/core/internal/workload/images"
)

func TestDynamoDBLocalBucketLifecycle(t *testing.T) {
	const arn = "arn:aws:dynamodb:us-east-1:111111111111:table/example-provisioning"
	cfg := dynamotest.Config(t, arn)
	ctx := t.Context()
	store, err := Open(ctx, cfg, arn)
	if err != nil {
		t.Fatal(err)
	}
	b1 := bucket.Binding{Project: "reports", Kind: "s3-bucket", Name: "archive", PhysicalName: "reports-archive", Environment: "dev", Offering: "standard", Account: "111111111111", ID: "binding-1"}
	if _, err := store.Reserve(ctx, b1, 0); err == nil {
		t.Fatal("created at zero limit")
	}
	if _, err := store.Reserve(ctx, b1, 2); err != nil {
		t.Fatal(err)
	}
	transition := func(b bucket.Binding, from, to string) {
		t.Helper()
		if err := store.Transition(ctx, b, from, to); err != nil {
			t.Fatal(err)
		}
	}
	transition(b1, bucket.InFlight, bucket.Ready)
	transition(b1, bucket.Ready, bucket.Retained)
	b2 := b1
	b2.ID, b2.Name, b2.PhysicalName = "binding-2", "results", "reports-results"
	b3 := b2
	b3.ID, b3.Name, b3.PhysicalName, b3.Environment, b3.Offering = "binding-3", "daily", "reports-daily", "prod", "alternate"
	type result struct {
		b   bucket.Binding
		err error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, b := range []bucket.Binding{b2, b3} {
		wg.Add(1)
		go func() { defer wg.Done(); <-start; _, err := store.Reserve(ctx, b, 2); results <- result{b, err} }()
	}
	close(start)
	wg.Wait()
	close(results)
	var winner bucket.Binding
	for r := range results {
		if r.err == nil {
			if winner.ID != "" {
				t.Fatal("both requests acquired the last slot")
			}
			winner = r.b
		} else if !strings.Contains(r.err.Error(), "2 occupied") {
			t.Fatalf("unexpected rejection: %v", r.err)
		}
	}
	if winner.ID == "" {
		t.Fatal("neither request acquired capacity")
	}
	checkUsage := func(want int) {
		t.Helper()
		count, err := store.Usage(ctx, b1.Project, b1.Kind)
		if err != nil || count != want {
			t.Fatalf("usage %d want %d: %v", count, want, err)
		}
	}
	checkUsage(2)
	// A retry with a fresh proposal reopens the winning reservation even while admission is paused.
	retry := winner
	retry.ID = "fresh-proposal"
	r, err := store.Reserve(ctx, retry, 0)
	if err != nil || r.Binding != winner || r.Status != bucket.InFlight {
		t.Fatalf("retry: %+v %v", r, err)
	}
	retry.Environment = "changed-target"
	if _, err := store.Reserve(ctx, retry, 3); err == nil {
		t.Fatal("allowed retarget")
	}
	transition(winner, bucket.InFlight, bucket.Ready)
	transition(winner, bucket.Ready, bucket.Ready)
	rows, err := store.List(ctx, b1.Project, b1.Kind)
	if err != nil || len(rows) != 2 {
		t.Fatalf("ownership inventory: %+v %v", rows, err)
	}
	checkUsage(2)
	if err := store.Release(ctx, b1, bucket.Retained); err != nil {
		t.Fatal(err)
	}
	checkUsage(1)
	if _, err := store.Reserve(ctx, b1, 2); err == nil {
		t.Fatal("released reservation replayed")
	}
	next := b1
	next.ID = "fresh-archive"
	if _, err := store.Reserve(ctx, next, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Reserve(ctx, b1, 2); err == nil {
		t.Fatal("released binding matched new owner")
	}
	if err := store.Release(ctx, b1, bucket.Retained); err != nil {
		t.Fatal(err)
	}
	checkUsage(2)
	rows, err = store.List(ctx, b1.Project, b1.Kind)
	if err != nil || len(rows) != 2 {
		t.Fatalf("tombstone appeared as a binding: %+v %v", rows, err)
	}
	if err := store.Transition(ctx, b1, bucket.InFlight, bucket.Ready); err == nil {
		t.Fatal("stale writer updated new owner")
	}
	anotherProject := b2
	anotherProject.Project = "other"
	if _, err := store.Reserve(ctx, anotherProject, 1); err != nil {
		t.Fatal(err)
	}
	transition(anotherProject, bucket.InFlight, bucket.NameConflict)
	conflict, err := store.Lookup(ctx, anotherProject.Project, anotherProject.Kind, anotherProject.Name)
	if err != nil || conflict == nil || conflict.Binding != anotherProject || conflict.Status != bucket.NameConflict {
		t.Fatalf("recorded collision: %+v, %v", conflict, err)
	}
	if err := store.Transition(ctx, anotherProject, bucket.InFlight, bucket.Ready); err == nil {
		t.Fatal("stale writer overwrote a confirmed collision")
	}
	if err := store.Release(ctx, anotherProject, bucket.NameConflict); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Reserve(ctx, anotherProject, 1); err == nil {
		t.Fatal("released conflicting generation replayed")
	}

	// Image repositories and publishers hold their own slots, apart from buckets.
	repository := bucket.Binding{Project: "reports", Kind: images.Kind, Name: "api", PhysicalName: "reports-api", Environment: "prod", Offering: "public-image", Account: "111111111111", ID: "image-1"}
	publisher := repository
	publisher.Kind, publisher.Name, publisher.PhysicalName, publisher.ID = images.PublisherKind, "publish", "jaws-publish-reports-publish", "publisher-1"
	for _, b := range []bucket.Binding{repository, publisher} {
		if _, err := store.Reserve(ctx, b, 1); err != nil {
			t.Fatal(err)
		}
		transition(b, bucket.InFlight, bucket.Ready)
		if count, err := store.Usage(ctx, b.Project, b.Kind); err != nil || count != 1 {
			t.Fatalf("%s usage %d: %v", b.Kind, count, err)
		}
	}
	second := repository
	second.Name, second.PhysicalName, second.ID = "worker", "reports-worker", "image-2"
	if _, err := store.Reserve(ctx, second, 1); err == nil || !strings.Contains(err.Error(), "1 occupied") {
		t.Fatalf("image repository quota: %v", err)
	}
	checkUsage(2)
}
