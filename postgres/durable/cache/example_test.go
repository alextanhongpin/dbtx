package cache_test

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	_ "github.com/lib/pq"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable/cache"
	"github.com/alextanhongpin/dbtx/postgres/durable/repository"
)

// Use case: a product page shows a shipping quote from a slow, metered
// carrier API. Every replica of the service shares the cache in PostgreSQL,
// so the carrier is called once per TTL however many requests and replicas
// miss at the same moment (stampede protection): one caller computes under a
// compute lease, the others wait for its value.
//
// When the warehouse address changes, InvalidateTx drops the quote in the
// same transaction, so the cache never outlives a committed change and is not
// dropped for a change that rolled back.
func Example_shippingQuote() {
	ctx := context.Background()
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	atomic := dbtx.New(sqlDB)
	c, err := cache.New(cache.Config{DB: atomic, Prefix: "shipping:"})
	if err != nil {
		log.Fatal(err)
	}

	type quote struct {
		Cents int    `json:"cents"`
		Days  int    `json:"days"`
		From  string `json:"from"`
	}
	var (
		mu        sync.Mutex
		calls     int
		warehouse = "SG-1"
	)
	carrierAPI := func(ctx context.Context) (quote, error) {
		mu.Lock()
		calls++
		from := warehouse
		mu.Unlock()
		time.Sleep(100 * time.Millisecond) // slow and billed per call
		return quote{Cents: 1200, Days: 3, From: from}, nil
	}
	opts := cache.Options{
		TTL:      10 * time.Minute, // fresh for 10 minutes
		StaleFor: time.Hour,        // then served stale while one caller refreshes
	}

	// Twenty concurrent requests on a cold cache.
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := c.GetOrCompute(ctx, "sku-1:SG", opts, carrierAPI); err != nil {
				log.Fatal(err)
			}
		})
	}
	wg.Wait()
	q, err := c.GetOrCompute(ctx, "sku-1:SG", opts, carrierAPI)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("quote %+v, carrier calls: %d\n", q, calls)

	// The warehouse moves: invalidate with the change, in one transaction.
	err = atomic.RunInTx(ctx, func(txCtx context.Context) error {
		// ... UPDATE warehouses through atomic.DBTx(txCtx) ...
		mu.Lock()
		warehouse = "SG-2"
		mu.Unlock()
		return c.InvalidateTx(txCtx, "sku-1:SG")
	})
	if err != nil {
		log.Fatal(err)
	}
	q, err = c.GetOrCompute(ctx, "sku-1:SG", opts, carrierAPI)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("after invalidation: quote %+v, carrier calls: %d\n", q, calls)

	// The table is UNLOGGED and disposable; purge expired entries periodically.
	_, _ = c.Purge(ctx, 1000)

	// Output:
	// quote {Cents:1200 Days:3 From:SG-1}, carrier calls: 1
	// after invalidation: quote {Cents:1200 Days:3 From:SG-2}, carrier calls: 2
}

// Use case: memoize a currency conversion rate from an external FX API per
// currency pair. Func wraps the call once; callers use it like the original
// function and learn whether the value came from the cache.
func ExampleFunc() {
	ctx := context.Background()
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	c, err := cache.New(cache.Config{DB: dbtx.New(sqlDB), Prefix: "fx:"})
	if err != nil {
		log.Fatal(err)
	}

	type pair struct{ From, To string }
	rate := cache.Func(cache.FuncConfig[pair]{
		Cache:   c,
		Key:     func(_ context.Context, p pair) (string, error) { return p.From + "-" + p.To, nil },
		Options: cache.Options{TTL: time.Minute, StaleFor: 5 * time.Minute},
	}, func(ctx context.Context, p pair) (float64, error) {
		fmt.Println("calling FX API for", p.From, p.To)
		return 1.35, nil
	})

	for range 2 {
		r, loaded, err := rate(ctx, pair{"USD", "SGD"})
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println("USD-SGD", r, "from cache:", loaded)
	}

	// Output:
	// calling FX API for USD SGD
	// USD-SGD 1.35 from cache: false
	// USD-SGD 1.35 from cache: true
}
