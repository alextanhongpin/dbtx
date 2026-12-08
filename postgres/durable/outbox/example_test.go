package outbox_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	_ "github.com/lib/pq"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/outbox"
	"github.com/alextanhongpin/dbtx/postgres/durable/repository"
)

// Use case: publish OrderPlaced and OrderPaid events to a message broker
// (Kafka, NATS, SNS, ...) reliably. Writing the order and calling the broker
// directly loses the event if the process dies in between; instead the event
// is stored in the order's transaction and a relay publishes it afterwards,
// at least once, retrying while the broker is down.
//
// The topic is ordered: the events of one order get a gapless Seq (1, 2, ...)
// and are published in that order.
func Example_orderEvents() {
	ctx := context.Background()
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS shop_orders (
		id text PRIMARY KEY, status text NOT NULL)`); err != nil {
		log.Fatal(err)
	}
	atomic := dbtx.New(sqlDB)

	ob, err := outbox.New(outbox.Config{DB: atomic, Topics: map[string]outbox.TopicConfig{
		"order.events": {
			Ordered:       true,
			OnHeadFailure: outbox.HeadBlock, // a head that keeps failing stops its stream only
			Backoff:       durable.ExponentialBackoff(10*time.Millisecond, time.Second),
		},
	}})
	if err != nil {
		log.Fatal(err)
	}

	type orderEvent struct {
		OrderID string `json:"order_id"`
		Total   int    `json:"total_cents,omitempty"`
	}

	// The business write and the event commit together, or not at all.
	err = atomic.RunInTx(ctx, func(txCtx context.Context) error {
		if _, err := atomic.DBTx(txCtx).ExecContext(txCtx,
			`INSERT INTO shop_orders (id, status) VALUES ('1001', 'placed')`); err != nil {
			return err
		}
		_, err := ob.Publish(txCtx, outbox.Event{
			Topic: "order.events", Type: "order.placed", AggregateKey: "order:1001",
			Payload: orderEvent{OrderID: "1001", Total: 4200},
		})
		return err
	})
	if err != nil {
		log.Fatal(err)
	}
	err = atomic.RunInTx(ctx, func(txCtx context.Context) error {
		if _, err := atomic.DBTx(txCtx).ExecContext(txCtx,
			`UPDATE shop_orders SET status = 'paid' WHERE id = '1001'`); err != nil {
			return err
		}
		_, err := ob.Publish(txCtx, outbox.Event{
			Topic: "order.events", Type: "order.paid", AggregateKey: "order:1001",
			Payload: orderEvent{OrderID: "1001"},
		})
		return err
	})
	if err != nil {
		log.Fatal(err)
	}

	// Publishing outside a transaction is refused (unless Config.AllowNoTx),
	// because the event would no longer commit with the business change.
	_, err = ob.Publish(ctx, outbox.Event{Topic: "order.events", Type: "order.paid", AggregateKey: "order:1001"})
	fmt.Println("publish without a transaction:", errors.Is(err, durable.ErrNotInTx))

	// The relay side: any number of relays may run, in any process.
	var (
		mu        sync.Mutex
		calls     int
		delivered = make(chan struct{})
	)
	broker := outbox.PublisherFunc(func(ctx context.Context, msgs []outbox.Message) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			// Nothing accepted: the whole batch is retried after the backoff.
			fmt.Println("broker: unavailable")
			return 0, errors.New("broker: connection refused")
		}
		for _, m := range msgs {
			// Use m.ID (stable across retries) or AggregateKey+Seq as the
			// message key so consumers can drop duplicates.
			fmt.Printf("broker: %s %s %s seq=%d %s\n", m.Topic, m.Type, m.AggregateKey, m.Seq, m.Payload)
			if m.Seq == 2 {
				close(delivered)
			}
		}
		return len(msgs), nil // how many, from the start of msgs, were accepted
	})
	relay, err := outbox.NewRelay(ob, outbox.RelayConfig{
		Publisher:    broker,
		PollInterval: 20 * time.Millisecond, // default 500ms
	})
	if err != nil {
		log.Fatal(err)
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- relay.Run(runCtx) }()

	<-delivered
	stop() // outcomes being recorded are still written (RecordTimeout)
	<-done

	info, err := ob.Stream(ctx, "order.events", "order:1001")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("stream:", info.Status, "last published seq:", info.LastPublishedSeq)

	// Output:
	// publish without a transaction: true
	// broker: unavailable
	// broker: order.events order.placed order:1001 seq=1 {"order_id": "1001", "total_cents": 4200}
	// broker: order.events order.paid order:1001 seq=2 {"order_id": "1001"}
	// stream: active last published seq: 2
}

// Use case: keep a search index table in step with products without a
// broker. With a Handler instead of a Publisher, the relay consumes events
// in-process: each event is handled in the transaction that marks it
// published, so the handler's writes and the acknowledgement commit together.
// A failing handler rolls back, spends an attempt and is retried; after
// MaxAttempts the event becomes a dead letter.
func Example_inProcessHandler() {
	ctx := context.Background()
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS search_products (
		id text PRIMARY KEY, title text NOT NULL)`); err != nil {
		log.Fatal(err)
	}
	atomic := dbtx.New(sqlDB)

	ob, err := outbox.New(outbox.Config{DB: atomic, Topics: map[string]outbox.TopicConfig{
		"product.changed": {MaxAttempts: 1}, // unordered; dead-letter after one failure
	}})
	if err != nil {
		log.Fatal(err)
	}
	for _, id := range []string{"p1", "bad"} {
		err := atomic.RunInTx(ctx, func(txCtx context.Context) error {
			// ... update the products table through atomic.DBTx(txCtx) ...
			_, err := ob.Publish(txCtx, outbox.Event{Topic: "product.changed", Type: "product.updated",
				Payload: map[string]string{"id": id, "title": "Blue mug"}})
			return err
		})
		if err != nil {
			log.Fatal(err)
		}
	}

	relay, err := outbox.NewRelay(ob, outbox.RelayConfig{
		Handler: func(txCtx context.Context, m outbox.Message) error {
			if string(m.Payload) == `{"id": "bad", "title": "Blue mug"}` {
				return errors.New("index: rejected document")
			}
			_, err := atomic.DBTx(txCtx).ExecContext(txCtx,
				`INSERT INTO search_products (id, title) SELECT p->>'id', p->>'title' FROM (SELECT $1::jsonb AS p) s
				 ON CONFLICT (id) DO UPDATE SET title = EXCLUDED.title`, []byte(m.Payload))
			return err
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	// RunOnce handles one batch; production code calls relay.Run(ctx).
	if _, err := relay.RunOnce(ctx); err != nil {
		log.Fatal(err)
	}

	var indexed int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM search_products`).Scan(&indexed); err != nil {
		log.Fatal(err)
	}
	dead, err := ob.DeadLetters(ctx, "product.changed", 10)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("indexed:", indexed)
	fmt.Println("dead letters:", len(dead), dead[0].LastError)
	// After fixing the cause: ob.Requeue(ctx, dead[0].ID). Purge old ones with
	// ob.PurgeDead and published events with ob.PurgePublished.

	// Output:
	// indexed: 1
	// dead letters: 1 index: rejected document
}
