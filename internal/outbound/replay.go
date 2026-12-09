package outbound

import (
	"context"
	"fmt"
	"strings"

	"github.com/DeviJoe/email-multisender/internal/store"
)

// ReplayActivity reads retained notifications up to the live reader's saved position.
// The live reader owns everything after that checkpoint.
func (s Stream) ReplayActivity(ctx context.Context) (map[string]int, error) {
	shards, err := s.shards(ctx)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int)
	for _, shard := range shards {
		if err := s.replayShard(ctx, shard, counts); err != nil {
			return counts, fmt.Errorf("replay shard %s: %w", shard, err)
		}
	}
	return counts, nil
}

func (s Stream) replayShard(ctx context.Context, shard string, counts map[string]int) error {
	point, err := s.Store.Checkpoint(ctx, s.Name, shard)
	if err != nil || point.Sequence == "" {
		return err
	}
	iterator, err := s.getIterator(ctx, shard, "")
	if err != nil {
		return err
	}
	for iterator != "" {
		response, err := s.getRecords(ctx, iterator)
		if err != nil {
			return err
		}
		var events []store.Event
		finished := false
		for _, record := range response.Records {
			if record.SequenceNumber == "" {
				return fmt.Errorf("Data Streams record has no sequence number")
			}
			order := compareSequence(record.SequenceNumber, point.Sequence)
			if order <= 0 {
				parsed, err := parseEvent(record.Data)
				if err != nil {
					counts["invalid"]++
				}
				events = append(events, parsed...)
			}
			if order >= 0 {
				finished = true
				break
			}
		}
		if err := s.Store.ReplayActivity(ctx, events); err != nil {
			return err
		}
		for _, event := range events {
			counts[event.Kind]++
		}
		if finished || len(response.Records) == 0 {
			return nil
		}
		iterator = response.NextShardIterator
	}
	return nil
}

func compareSequence(first, second string) int {
	first, second = strings.TrimLeft(first, "0"), strings.TrimLeft(second, "0")
	if len(first) != len(second) {
		return len(first) - len(second)
	}
	return strings.Compare(first, second)
}
