// Command fakemayar runs a fake Mayar server for local development, so the
// service can be tried without a Mayar account. It handles no real payments.
package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"github.com/farelkdhfi/payrecon/internal/fakemayar"
)

func main() {
	apiKey := os.Getenv("MAYAR_API_KEY")
	if apiKey == "" {
		log.Fatal("MAYAR_API_KEY is required")
	}
	srv := &http.Server{
		Addr:              ":9090",
		Handler:           fakemayar.New(apiKey),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Print("fake Mayar is listening on ", srv.Addr)
	log.Fatal(srv.ListenAndServe())
}
