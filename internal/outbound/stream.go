package outbound

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/google/uuid"
)

type Stream struct {
	Client   *Client
	Store    store.Store
	Endpoint string
	Name     string
}

type shardCursor struct {
	point    store.Checkpoint
	iterator string
}

func (s Stream) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if err := s.consumeAsLeader(ctx); err != nil && ctx.Err() == nil {
			slog.Error("delivery events", "stream", s.Name, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (s Stream) consumeAsLeader(ctx context.Context) error {
	conn, err := s.Store.DB.Acquire(ctx)
	if err != nil {
		return err
	}
	var locked bool
	err = conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1, 811295608))", s.Name).Scan(&locked)
	if err != nil || !locked {
		conn.Release()
		return err
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		// Closing the dedicated connection also releases the session lock.
		_ = conn.Hijack().Close(stop)
	}()

	cursors := make(map[string]*shardCursor)
	var refreshAt time.Time
	for ctx.Err() == nil {
		if err := conn.Conn().Ping(ctx); err != nil {
			return err
		}
		if time.Now().After(refreshAt) {
			shards, err := s.shards(ctx)
			if err != nil {
				return err
			}
			for _, shard := range shards {
				if cursors[shard] != nil {
					continue
				}
				point, err := s.Store.Checkpoint(ctx, s.Name, shard)
				if err != nil {
					return err
				}
				cursors[shard] = &shardCursor{point: point}
			}
			refreshAt = time.Now().Add(30 * time.Second)
		}
		for shard, cursor := range cursors {
			if cursor.point.Finished {
				continue
			}
			if err := s.read(ctx, shard, cursor); err != nil && ctx.Err() == nil {
				slog.Error("read delivery events", "stream", s.Name, "shard", shard, "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(2 * time.Second):
		}
	}
	return nil
}

func (s Stream) kinesis(ctx context.Context, action string, input, output any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return s.Client.call(ctx, s.Endpoint, "kinesis", "application/x-amz-json-1.1", "Kinesis_20131202."+action, input, output)
}

func (s Stream) shards(ctx context.Context) ([]string, error) {
	var shards []string
	var start string
	for {
		input := struct {
			StreamName            string
			ExclusiveStartShardID string `json:"ExclusiveStartShardId,omitempty"`
		}{s.Name, start}
		var response struct {
			StreamDescription struct {
				HasMoreShards bool
				Shards        []struct{ ShardID string }
			}
		}
		if err := s.kinesis(ctx, "DescribeStream", input, &response); err != nil {
			return nil, err
		}
		for _, shard := range response.StreamDescription.Shards {
			shards = append(shards, shard.ShardID)
		}
		if !response.StreamDescription.HasMoreShards {
			return shards, nil
		}
		page := response.StreamDescription.Shards
		if len(page) == 0 || page[len(page)-1].ShardID == start {
			return nil, errors.New("Data Streams did not advance shard pagination")
		}
		start = page[len(page)-1].ShardID
	}
}

func (s Stream) getIterator(ctx context.Context, shard, sequence string) (string, error) {
	input := struct {
		StreamName             string
		ShardID                string `json:"ShardId"`
		ShardIteratorType      string
		StartingSequenceNumber string `json:",omitempty"`
	}{s.Name, shard, "TRIM_HORIZON", sequence}
	if sequence != "" {
		input.ShardIteratorType = "AFTER_SEQUENCE_NUMBER"
	}
	var response struct{ ShardIterator, Iterator string }
	err := s.kinesis(ctx, "GetShardIterator", input, &response)
	if response.ShardIterator == "" {
		return response.Iterator, err
	}
	return response.ShardIterator, err
}

func (s Stream) read(ctx context.Context, shard string, cursor *shardCursor) error {
	if cursor.iterator == "" {
		iterator, err := s.getIterator(ctx, shard, cursor.point.Sequence)
		var failure *apiError
		if cursor.point.Sequence != "" && errors.As(err, &failure) &&
			(failure.Code == "TrimmedDataAccessException" || failure.Code == "InvalidArgumentException") {
			slog.Warn("delivery checkpoint outside the stream retention window", "shard", shard)
			iterator, err = s.getIterator(ctx, shard, "")
		}
		if err != nil {
			return err
		}
		if iterator == "" {
			return errors.New("Data Streams returned an empty shard iterator")
		}
		cursor.iterator = iterator
	}

	input := struct {
		ShardIterator string
		Limit         int
	}{cursor.iterator, 100}
	var response struct {
		NextShardIterator string
		Records           []struct {
			Data           []byte
			SequenceNumber string
		}
	}
	if err := s.kinesis(ctx, "GetRecords", input, &response); err != nil {
		cursor.iterator = ""
		return err
	}

	point := cursor.point
	point.Finished = response.NextShardIterator == ""
	var events []store.Event
	for _, record := range response.Records {
		if record.SequenceNumber == "" {
			return errors.New("Data Streams record has no sequence number")
		}
		point.Sequence = record.SequenceNumber
		parsed, err := parseEvent(record.Data)
		if err != nil {
			slog.Warn("invalid delivery event", "shard", shard, "sequence", record.SequenceNumber)
			continue
		}
		events = append(events, parsed...)
	}
	if point != cursor.point {
		save, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := s.Store.RecordEvents(save, s.Name, shard, point, events); err != nil {
			cursor.iterator = ""
			return err
		}
	}
	cursor.iterator = response.NextShardIterator
	cursor.point = point
	return nil
}

type eventRecipient struct {
	EmailAddress, Status, DiagnosticCode string
}

type notification struct {
	EventType string
	Mail      struct {
		MessageID string
		Timestamp time.Time
		Tags      map[string][]string
		Headers   []struct{ Name, Value string }
	}
	Delivery struct {
		Timestamp  time.Time
		Recipients []string
	}
	Bounce struct {
		Timestamp                 time.Time
		BounceType, BounceSubType string
		BouncedRecipients         []eventRecipient
	}
	DeliveryDelay struct {
		Timestamp         time.Time
		DelayedRecipients []eventRecipient
	}
	Failure   struct{ ErrorMessage string }
	Complaint struct {
		Timestamp            time.Time
		ComplainedRecipients []eventRecipient
	}
	Subscription struct{ Timestamp time.Time }
}

func parseEvent(data []byte) ([]store.Event, error) {
	var n notification
	if err := json.Unmarshal(data, &n); err != nil {
		return nil, err
	}
	if n.Mail.MessageID == "" || n.Mail.Timestamp.IsZero() {
		return nil, fmt.Errorf("event %q is missing message metadata", n.EventType)
	}
	var id uuid.UUID
	if values := n.Mail.Tags[deliveryTag]; len(values) == 1 {
		id, _ = uuid.Parse(values[0])
	}
	if id == uuid.Nil {
		for _, header := range n.Mail.Headers {
			if strings.EqualFold(header.Name, smtpDeliveryHeader) {
				id, _ = uuid.Parse(strings.TrimSpace(header.Value))
				break
			}
		}
	}
	var events []store.Event
	add := func(status, address, detail, suppression string, at time.Time) {
		if at.IsZero() {
			at = n.Mail.Timestamp
		}
		detail = strings.Join(strings.Fields(strings.ReplaceAll(detail, "\x00", "")), " ")
		events = append(events, store.Event{
			CorrelationID: id, ProviderID: n.Mail.MessageID, Status: status,
			Address: strings.ToLower(address), Detail: fmt.Sprintf("%.500s", detail), Suppression: suppression, At: at,
		})
	}
	switch n.EventType {
	case "Send":
		add("accepted", "", "", "", n.Mail.Timestamp)
	case "Delivery":
		for _, address := range n.Delivery.Recipients {
			add("delivered", address, "", "", n.Delivery.Timestamp)
		}
	case "DeliveryDelay":
		for _, recipient := range n.DeliveryDelay.DelayedRecipients {
			add("delayed", recipient.EmailAddress, recipient.Status+" "+recipient.DiagnosticCode, "", n.DeliveryDelay.Timestamp)
		}
	case "Bounce":
		for _, recipient := range n.Bounce.BouncedRecipients {
			detail := strings.TrimSpace(recipient.Status + " " + recipient.DiagnosticCode)
			if detail == "" {
				detail = n.Bounce.BounceSubType
			}
			reason := ""
			if strings.EqualFold(n.Bounce.BounceType, "Permanent") && !store.IsDeliveryPolicyRejection(detail) {
				reason = store.HardBounce
			}
			add("bounced", recipient.EmailAddress, detail, reason, n.Bounce.Timestamp)
		}
	case "Rendering Failure":
		add("failed", "", n.Failure.ErrorMessage, "", n.Mail.Timestamp)
	case "Complaint":
		if len(n.Complaint.ComplainedRecipients) == 0 {
			add("", "", "", store.Complaint, n.Complaint.Timestamp)
		}
		for _, recipient := range n.Complaint.ComplainedRecipients {
			add("", recipient.EmailAddress, "", store.Complaint, n.Complaint.Timestamp)
		}
	case "Subscription":
		// The message has exactly one recipient, resolved by its provider ID or tag.
		add("", "", "", store.Unsubscribed, n.Subscription.Timestamp)
	}
	return events, nil
}
