package keys_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"time"

	_ "github.com/lib/pq"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/keys"
	"github.com/alextanhongpin/dbtx/postgres/durable/repository"
)

// Use case: POST /payments with an Idempotency-Key header. Mobile clients
// retry on timeouts, so the same payment request can arrive several times;
// it must create one payment and every retry must get the first response.
//
// Do runs the handler once per (Scope, Key). The payment row and the stored
// response commit in one transaction, so a crash in between leaves neither.
// A retry with the same key and body replays the response; the same key with
// a different body is a client bug (422). A declined card is a final answer:
// returning durable.Permanent with a response stores and replays it too.
func Example_idempotentPayments() {
	ctx := context.Background()
	sqlDB, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := sqlDB.ExecContext(ctx, repository.Schema); err != nil {
		log.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS api_payments (
		id bigserial PRIMARY KEY, amount int NOT NULL)`); err != nil {
		log.Fatal(err)
	}
	atomic := dbtx.New(sqlDB)
	k, err := keys.New(keys.Config{
		DB:          atomic,
		Retention:   24 * time.Hour, // how long responses are replayed
		MaxAttempts: 5,              // failed attempts per key before ErrExhausted
	})
	if err != nil {
		log.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /payments", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !json.Valid(body) {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			http.Error(w, "Idempotency-Key required", http.StatusBadRequest)
			return
		}
		tenant := "t1" // from authentication; never share a scope across tenants
		resp, err := k.Do(r.Context(), keys.Request{Scope: tenant + ":payments.create", Key: key, Body: body},
			func(txCtx context.Context) (keys.Response, error) {
				var req struct{ Amount int }
				if err := json.Unmarshal(body, &req); err != nil {
					return keys.Response{}, err
				}
				if req.Amount > 10000 {
					// A final business answer: stored and replayed, not retried.
					return keys.Response{Status: http.StatusPaymentRequired, Body: json.RawMessage(`{"error": "card declined"}`)},
						durable.Permanent(errors.New("card declined"))
				}
				var id int64
				if err := atomic.DBTx(txCtx).QueryRowContext(txCtx,
					`INSERT INTO api_payments (amount) VALUES ($1) RETURNING id`, req.Amount).Scan(&id); err != nil {
					return keys.Response{}, err // counts as a failed attempt; the client may retry
				}
				return keys.Response{
					Status: http.StatusCreated,
					Body:   json.RawMessage(fmt.Sprintf(`{"id": %d, "amount": %d}`, id, req.Amount)),
				}, nil
			})
		var backoff *keys.BackoffError
		switch {
		case errors.Is(err, durable.ErrRequestMismatch):
			http.Error(w, "Idempotency-Key reused with a different body", http.StatusUnprocessableEntity)
		case errors.Is(err, durable.ErrInFlight): // a duplicate is running right now
			w.Header().Set("Retry-After", "1")
			http.Error(w, "request in progress", http.StatusConflict)
		case errors.As(err, &backoff): // an earlier attempt failed; wait before retrying
			w.Header().Set("Retry-After", strconv.Itoa(int(time.Until(backoff.RetryAfter).Seconds())+1))
			http.Error(w, "retry later", http.StatusServiceUnavailable)
		case errors.Is(err, keys.ErrExhausted):
			http.Error(w, "request failed permanently", http.StatusInternalServerError)
		case err != nil && resp.Status == 0:
			http.Error(w, "internal error", http.StatusInternalServerError)
		default: // first run, replay, or a stored permanent failure
			w.WriteHeader(resp.Status)
			_, _ = w.Write(resp.Body)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	post := func(key, body string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/payments", strings.NewReader(body))
		req.Header.Set("Idempotency-Key", key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			log.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		fmt.Printf("%s %s -> %d %s\n", key, body, res.StatusCode, strings.TrimSpace(string(b)))
	}
	post("key-1", `{"amount": 500}`)
	post("key-1", `{"amount":500}`) // retry: equal as JSON, so replayed
	post("key-1", `{"amount": 900}`)
	post("key-2", `{"amount": 99999}`)
	post("key-2", `{"amount": 99999}`)

	var n int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM api_payments`).Scan(&n); err != nil {
		log.Fatal(err)
	}
	fmt.Println("payments created:", n)

	// Do opens its own transaction to claim the key, so it refuses to run
	// inside yours: the claim must be visible to concurrent retries at once.
	err = atomic.RunInTx(ctx, func(txCtx context.Context) error {
		_, err := k.Do(txCtx, keys.Request{Scope: "t1:payments.create", Key: "key-3"},
			func(context.Context) (keys.Response, error) { return keys.Response{Status: 200}, nil })
		return err
	})
	fmt.Println("Do inside a transaction:", errors.Is(err, durable.ErrTxInContext))

	// Run periodically: deletes keys whose retention has passed.
	_, _ = k.Purge(ctx, 1000)

	// Output:
	// key-1 {"amount": 500} -> 201 {"id": 1, "amount": 500}
	// key-1 {"amount":500} -> 201 {"id": 1, "amount": 500}
	// key-1 {"amount": 900} -> 422 Idempotency-Key reused with a different body
	// key-2 {"amount": 99999} -> 402 {"error": "card declined"}
	// key-2 {"amount": 99999} -> 402 {"error": "card declined"}
	// payments created: 1
	// Do inside a transaction: true
}
