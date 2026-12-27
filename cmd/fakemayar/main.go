// Command fakemayar runs a fake Mayar server for local development, so the
// service can be tried without a Mayar account. It handles no real payments.
package main

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/farelkdhfi/payrecon/internal/fakemayar"
)

func main() {
	apiKey, webhookURL := os.Getenv("MAYAR_API_KEY"), os.Getenv("WEBHOOK_URL")
	if apiKey == "" || webhookURL == "" {
		log.Fatal("MAYAR_API_KEY and WEBHOOK_URL are required")
	}
	fake := fakemayar.New(apiKey)
	client := &http.Client{Timeout: 10 * time.Second}

	mux := http.NewServeMux()
	mux.Handle("/", fake)
	// Plays the customer: pays an invoice and sends the webhook.
	mux.HandleFunc("POST /fake/invoices/{id}/pay", func(w http.ResponseWriter, r *http.Request) {
		inv, ok := fake.Pay(r.PathValue("id"))
		if !ok {
			http.Error(w, "invoice not found", http.StatusNotFound)
			return
		}
		status, err := sendWebhook(r, client, webhookURL, fakemayar.WebhookPayload(inv))
		if err != nil {
			http.Error(w, "paid, but the webhook could not be sent", http.StatusBadGateway)
			return
		}
		_, _ = fmt.Fprintf(w, "paid, webhook answered with %d\n", status)
	})

	srv := &http.Server{Addr: ":9090", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Print("fake Mayar is listening on ", srv.Addr)
	log.Fatal(srv.ListenAndServe())
}

func sendWebhook(r *http.Request, client *http.Client, url string, payload []byte) (int, error) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	return res.StatusCode, res.Body.Close()
}
