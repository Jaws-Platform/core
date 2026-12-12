package bucketledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/Jaws-Platform/core/internal/workload/images"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type item = map[string]types.AttributeValue

func str(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }
func num(i int) types.AttributeValue    { return &types.AttributeValueMemberN{Value: strconv.Itoa(i)} }

func field(row item, key string) string {
	v, _ := row[key].(*types.AttributeValueMemberS)
	if v == nil {
		return ""
	}
	return v.Value
}

// Contract labels cannot contain '/'. The partition survives policy changes,
// renamed offerings and re-enrollment. A logical name can have only one owner.
func key(project, kind, row string) item {
	return item{"pk": str(project + "/" + kind), "sk": str(row)}
}

func (s *Store) get(ctx context.Context, k item) (item, error) {
	r, err := s.db.GetItem(ctx, &dynamodb.GetItemInput{TableName: s.table, Key: k, ConsistentRead: aws.Bool(true)})
	if err != nil {
		return nil, err
	}
	return r.Item, nil
}

func (s *Store) Usage(ctx context.Context, project, kind string) (int, error) {
	row, err := s.get(ctx, key(project, kind, "quota"))
	if err != nil || len(row) == 0 {
		return 0, err
	}
	n, ok := row["occupied"].(*types.AttributeValueMemberN)
	if !ok {
		return 0, fmt.Errorf("quota record requires reconciliation")
	}
	count, err := strconv.Atoi(n.Value)
	if err != nil || count < 0 {
		return 0, fmt.Errorf("invalid occupied count in quota record")
	}
	return count, nil
}

func decode(row item, project, kind string) (*bucket.Record, error) {
	var r bucket.Record
	if err := json.Unmarshal([]byte(field(row, "binding")), &r.Binding); err != nil {
		return nil, fmt.Errorf("invalid ownership record: %w", err)
	}
	b := r.Binding
	r.Status = field(row, "phase")
	if b.Project != project || b.Kind != kind || b.Name == "" || b.ID == "" || b.Account == "" || b.PhysicalName == "" || field(row, "pk") != project+"/"+kind ||
		field(row, "sk") != "binding/"+b.Name || (r.Status != bucket.InFlight && r.Status != bucket.Ready && r.Status != bucket.Retained && r.Status != bucket.NameConflict) {
		return nil, fmt.Errorf("ownership record requires reconciliation")
	}
	return &r, nil
}

func (s *Store) Lookup(ctx context.Context, project, kind, name string) (*bucket.Record, error) {
	row, err := s.get(ctx, key(project, kind, "binding/"+name))
	if err != nil || len(row) == 0 {
		return nil, err
	}
	r, err := decode(row, project, kind)
	if err == nil && r.Binding.Name != name {
		return nil, fmt.Errorf("unexpected logical name in ownership record")
	}
	return r, err
}

func (s *Store) List(ctx context.Context, project, kind string) ([]bucket.Record, error) {
	var records []bucket.Record
	pages := dynamodb.NewQueryPaginator(s.db, &dynamodb.QueryInput{
		TableName: s.table, ConsistentRead: aws.Bool(true), KeyConditionExpression: aws.String("pk = :partition AND begins_with(sk, :prefix)"),
		ExpressionAttributeValues: item{":partition": str(project + "/" + kind), ":prefix": str("binding/")},
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range page.Items {
			r, err := decode(row, project, kind)
			if err != nil {
				return nil, err
			}
			records = append(records, *r)
		}
	}
	return records, nil
}

func (s *Store) matching(ctx context.Context, r *bucket.Record, b bucket.Binding) (*bucket.Record, error) {
	if r.Binding.ID != b.ID {
		spent, err := s.get(ctx, key(b.Project, b.Kind, "released/"+b.ID))
		if err != nil {
			return nil, err
		}
		if len(spent) != 0 {
			return nil, fmt.Errorf("binding %s was released; preview again", b.ID)
		}
	}
	b.ID = r.Binding.ID
	if b != r.Binding {
		return nil, fmt.Errorf("logical name %q already belongs to another binding; reconcile ownership", b.Name)
	}
	return r, nil
}

// DynamoDB cancels contending transactions before evaluating the counter.
// Back off on transaction conflicts so the loser observes the committed count.
func (s *Store) transact(ctx context.Context, writes ...types.TransactWriteItem) error {
	input := &dynamodb.TransactWriteItemsInput{TransactItems: writes}
	for attempt := 0; ; attempt++ {
		_, err := s.db.TransactWriteItems(ctx, input)
		var canceled *types.TransactionCanceledException
		if attempt >= 4 || !errors.As(err, &canceled) {
			return err
		}
		conflict := false
		for _, reason := range canceled.CancellationReasons {
			if aws.ToString(reason.Code) == "TransactionConflict" {
				conflict = true
			}
		}
		if !conflict {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After((25 * time.Millisecond) << attempt):
		}
	}
}

// standalone reports whether a binding is reserved by itself: a bucket outside
// hosting, an image repository or an image publisher.
func standalone(b bucket.Binding) bool {
	return b.HostingOwner == "" && (b.Kind == bucket.Kind || b.Kind == images.Kind || b.Kind == images.PublisherKind)
}

// Reserve commits the project-wide counter and the identity to be created in
// the same transaction. A lost response is resolved using a consistent read.
func (s *Store) Reserve(ctx context.Context, b bucket.Binding, limit int) (*bucket.Record, error) {
	if !standalone(b) {
		return nil, errors.New("use the coupled hosting reservation for a site or origin")
	}
	existing, err := s.Lookup(ctx, b.Project, b.Kind, b.Name)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return s.matching(ctx, existing, b)
	}
	if limit <= 0 {
		return nil, fmt.Errorf("creation paused by project quota %d", limit)
	}
	data, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	row := key(b.Project, b.Kind, "binding/"+b.Name)
	row["binding"] = str(string(data))
	row["phase"] = str(bucket.InFlight)
	writes := []types.TransactWriteItem{
		types.TransactWriteItem{Update: &types.Update{
			TableName: s.table, Key: key(b.Project, b.Kind, "quota"),
			UpdateExpression:          aws.String("ADD occupied :one"),
			ConditionExpression:       aws.String("attribute_not_exists(pk) OR (occupied >= :zero AND occupied < :limit)"),
			ExpressionAttributeValues: item{":one": num(1), ":zero": num(0), ":limit": num(limit)},
		}},
		types.TransactWriteItem{Put: &types.Put{TableName: s.table, Item: row, ConditionExpression: aws.String("attribute_not_exists(pk)")}},
		types.TransactWriteItem{ConditionCheck: &types.ConditionCheck{TableName: s.table, Key: key(b.Project, b.Kind, "released/"+b.ID),
			ConditionExpression: aws.String("attribute_not_exists(pk)")}},
	}
	if b.AdoptedConfig != "" {
		claim := item{"pk": str("adopted-bucket/" + b.PhysicalName), "sk": str("owner"), "binding": str(string(data))}
		writes = append(writes, types.TransactWriteItem{Put: &types.Put{
			TableName: s.table, Item: claim, ConditionExpression: aws.String("attribute_not_exists(pk)"),
		}})
	}
	err = s.transact(ctx, writes...)
	if err == nil {
		return &bucket.Record{Binding: b, Status: bucket.InFlight}, nil
	}
	if existing, readErr := s.Lookup(ctx, b.Project, b.Kind, b.Name); readErr == nil && existing != nil {
		return s.matching(ctx, existing, b)
	}
	if row, readErr := s.get(ctx, key(b.Project, b.Kind, "released/"+b.ID)); readErr == nil && len(row) != 0 {
		return nil, fmt.Errorf("binding %s was released; preview again", b.ID)
	}
	if count, readErr := s.Usage(ctx, b.Project, b.Kind); readErr == nil && count >= limit {
		return nil, fmt.Errorf("project quota reached: %d occupied, limit %d", count, limit)
	}
	return nil, fmt.Errorf("reserve %s slot: %w", b.Kind, err)
}

func (s *Store) Transition(ctx context.Context, b bucket.Binding, from, to string) error {
	if !standalone(b) {
		return errors.New("use the coupled hosting transition for a site or origin")
	}
	if !(to == bucket.Ready && (from == bucket.InFlight || from == bucket.Ready) || from == bucket.Ready && to == bucket.Retained || from == bucket.InFlight && to == bucket.NameConflict) {
		return fmt.Errorf("invalid ownership transition %q to %q", from, to)
	}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	_, err = s.db.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: s.table, Key: key(b.Project, b.Kind, "binding/"+b.Name), UpdateExpression: aws.String("SET phase = :next"),
		ConditionExpression:       aws.String("binding = :binding AND (phase = :previous OR phase = :next)"),
		ExpressionAttributeValues: item{":binding": str(string(data)), ":previous": str(from), ":next": str(to)},
	})
	return err
}

// Release is called only by protected owner reconciliation, after the owner has
// stopped writers and verified absence or completed transfer of this exact binding.
// Matching the full binding (including its unique ID) prevents a stale release
// from freeing a slot reallocated under the same name.
func (s *Store) Release(ctx context.Context, b bucket.Binding, from string) error {
	if !standalone(b) {
		return errors.New("a site origin cannot be released independently")
	}
	if from != bucket.Retained && from != bucket.InFlight && from != bucket.Ready && from != bucket.NameConflict {
		return fmt.Errorf("unknown binding status for owner reconciliation")
	}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	tombstone := key(b.Project, b.Kind, "released/"+b.ID)
	tombstone["binding"] = str(string(data))
	writes := []types.TransactWriteItem{
		types.TransactWriteItem{Delete: &types.Delete{TableName: s.table, Key: key(b.Project, b.Kind, "binding/"+b.Name),
			ConditionExpression:       aws.String("binding = :binding AND phase = :phase"),
			ExpressionAttributeValues: item{":binding": str(string(data)), ":phase": str(from)}}},
		types.TransactWriteItem{Update: &types.Update{TableName: s.table, Key: key(b.Project, b.Kind, "quota"), UpdateExpression: aws.String("ADD occupied :decrement"),
			ConditionExpression: aws.String("occupied >= :one"), ExpressionAttributeValues: item{":decrement": num(-1), ":one": num(1)}}},
		types.TransactWriteItem{Put: &types.Put{TableName: s.table, Item: tombstone, ConditionExpression: aws.String("attribute_not_exists(pk)")}},
	}
	if b.AdoptedConfig != "" {
		writes = append(writes, types.TransactWriteItem{Delete: &types.Delete{
			TableName: s.table, Key: item{"pk": str("adopted-bucket/" + b.PhysicalName), "sk": str("owner")},
			ConditionExpression: aws.String("binding = :binding"), ExpressionAttributeValues: item{":binding": str(string(data))},
		}})
	}
	err = s.transact(ctx, writes...)
	if err != nil {
		if row, readErr := s.get(ctx, key(b.Project, b.Kind, "released/"+b.ID)); readErr == nil && field(row, "binding") == string(data) {
			return nil
		}
	}
	return err
}
