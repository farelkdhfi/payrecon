// Package fakemayar imitates the Mayar endpoints that PayRecon uses, including
// their failure modes. Tests and the local demo use it.
package fakemayar

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// CreateMode selects how the server answers create requests.
type CreateMode int

const (
	// CreateOK creates the invoice and returns it.
	CreateOK CreateMode = iota
	// CreateThenHang creates the invoice but never answers.
	CreateThenHang
	// HangWithoutCreating never answers and creates nothing.
	HangWithoutCreating
	// CreateRateLimited answers 429.
	CreateRateLimited
	// CreateRejected answers 400.
	CreateRejected
	// CreateThenError creates the invoice but answers 500.
	CreateThenError
)

// Invoice is an invoice held by the fake server.
type Invoice struct {
	ID            string
	TransactionID string
	Email         string
	Amount        int64
	Status        string
	PaymentID     string
	ExtraData     json.RawMessage
	CreatedAt     time.Time
}

// Server is an http.Handler. Its zero value is not usable; call New.
type Server struct {
	mux    *http.ServeMux
	apiKey string

	mu          sync.Mutex
	mode        CreateMode
	getStatus   int
	hideExtra   bool
	invoices    []*Invoice
	createCalls int
	getCalls    int
	onCreate    func()
}

// New returns a server that accepts only the given API key.
func New(apiKey string) *Server {
	s := &Server{mux: http.NewServeMux(), apiKey: apiKey}
	s.mux.HandleFunc("POST /hl/v2/invoices/create", s.create)
	s.mux.HandleFunc("GET /hl/v2/invoices/filter", s.filter)
	s.mux.HandleFunc("GET /hl/v2/invoices/{id}", s.detail)
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+s.apiKey {
		reply(w, http.StatusUnauthorized, nil)
		return
	}
	s.mux.ServeHTTP(w, r)
}

// SetCreateMode changes how create requests are answered.
func (s *Server) SetCreateMode(mode CreateMode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mode = mode
}

// OnCreate runs f whenever a create request arrives, before it is answered.
func (s *Server) OnCreate(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onCreate = f
}

// SetReadStatus makes read requests fail with an HTTP status. Zero restores
// normal answers.
func (s *Server) SetReadStatus(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getStatus = status
}

// HideExtraData leaves extraData out of the list, as Mayar's examples do.
func (s *Server) HideExtraData(hide bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hideExtra = hide
}

// Update changes the invoice of a payment and returns the new state. It
// returns false when the payment has no invoice.
func (s *Server) Update(paymentID string, change func(*Invoice)) (Invoice, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, inv := range s.invoices {
		if inv.PaymentID == paymentID {
			change(inv)
			return *inv, true
		}
	}
	return Invoice{}, false
}

// Pay marks the invoice with the given ID as paid.
func (s *Server) Pay(invoiceID string) (Invoice, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, inv := range s.invoices {
		if inv.ID == invoiceID {
			inv.Status = "paid"
			return *inv, true
		}
	}
	return Invoice{}, false
}

// Invoices returns a copy of every invoice, oldest first.
func (s *Server) Invoices() []Invoice {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Invoice, len(s.invoices))
	for i, inv := range s.invoices {
		out[i] = *inv
	}
	return out
}

// Calls returns how many create and read requests arrived.
func (s *Server) Calls() (create, read int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createCalls, s.getCalls
}

// WebhookPayload returns the webhook that Mayar sends for an invoice. Its
// fields follow the examples in Mayar's webhook history documentation.
func WebhookPayload(inv Invoice) []byte {
	data, err := json.Marshal(map[string]any{
		"event": "payment.received",
		"data": map[string]any{
			"id": inv.TransactionID, "transactionId": inv.TransactionID, "productId": inv.ID,
			"status": "SUCCESS", "transactionStatus": "paid", "amount": inv.Amount, "customerEmail": inv.Email,
		},
	})
	if err != nil {
		panic(err) // Every value above can be encoded.
	}
	return data
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	// The body must be read in full before the server can notice that the
	// client disconnected.
	data, err := io.ReadAll(r.Body)
	var in struct {
		Email string `json:"email"`
		Items []struct {
			Quantity int64 `json:"quantity"`
			Rate     int64 `json:"rate"`
		} `json:"items"`
		ExtraData json.RawMessage `json:"extraData"`
	}
	if err != nil || json.Unmarshal(data, &in) != nil {
		reply(w, http.StatusBadRequest, nil)
		return
	}

	s.mu.Lock()
	s.createCalls++
	mode := s.mode
	if s.onCreate != nil {
		s.onCreate()
	}
	var inv *Invoice
	if mode == CreateOK || mode == CreateThenHang || mode == CreateThenError {
		inv = &Invoice{
			ID: uuid.NewString(), TransactionID: uuid.NewString(), Email: in.Email,
			Status: "unpaid", ExtraData: in.ExtraData, CreatedAt: time.Now(),
		}
		for _, item := range in.Items {
			inv.Amount += item.Quantity * item.Rate
		}
		var extra struct {
			PaymentID string `json:"noCustomer"`
		}
		_ = json.Unmarshal(in.ExtraData, &extra)
		inv.PaymentID = extra.PaymentID
		s.invoices = append(s.invoices, inv)
	}
	s.mu.Unlock()

	switch mode {
	case CreateOK:
		reply(w, http.StatusOK, map[string]any{
			"id": inv.ID, "transactionId": inv.TransactionID, "link": paymentURL(inv.ID),
		})
	case CreateThenHang, HangWithoutCreating:
		<-r.Context().Done()
	case CreateRateLimited:
		w.Header().Set("Retry-After", "30")
		reply(w, http.StatusTooManyRequests, nil)
	case CreateRejected:
		reply(w, http.StatusBadRequest, nil)
	case CreateThenError:
		reply(w, http.StatusInternalServerError, nil)
	}
}

func (s *Server) detail(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readFails(w) {
		return
	}
	for _, inv := range s.invoices {
		if inv.ID == r.PathValue("id") {
			reply(w, http.StatusOK, map[string]any{
				"id": inv.ID, "transactionId": inv.TransactionID, "amount": inv.Amount, "status": inv.Status,
				"link": inv.ID[:8], "paymentUrl": paymentURL(inv.ID),
				"transactions": []any{map[string]any{"id": inv.TransactionID, "extraData": inv.ExtraData}},
			})
			return
		}
	}
	reply(w, http.StatusNotFound, nil)
}

func (s *Server) filter(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readFails(w) {
		return
	}
	limit, err := strconv.Atoi(cmp.Or(r.URL.Query().Get("limit"), "10"))
	if err != nil {
		reply(w, http.StatusBadRequest, nil)
		return
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("startingAfter"))

	var matches []*Invoice
	for _, inv := range slices.Backward(s.invoices) {
		if strings.EqualFold(inv.Email, r.URL.Query().Get("email")) {
			matches = append(matches, inv)
		}
	}
	if len(matches) == 0 {
		reply(w, http.StatusNotFound, nil)
		return
	}
	end := min(offset+limit, len(matches))
	items := []any{}
	for _, inv := range matches[min(offset, end):end] {
		extra := inv.ExtraData
		if s.hideExtra {
			extra = nil
		}
		status := inv.Status
		if status == "unpaid" {
			status = "active"
		}
		items = append(items, map[string]any{
			"id": inv.ID, "amount": inv.Amount, "status": status, "link": inv.ID[:8],
			"createdAt":    inv.CreatedAt.UnixMilli(),
			"transactions": []any{map[string]any{"id": inv.TransactionID, "status": "created", "extraData": extra}},
		})
	}
	page := map[string]any{"statusCode": 200, "messages": "success", "data": items, "hasMore": end < len(matches), "nextStartingAfter": nil}
	if end < len(matches) {
		// The real cursor is a timestamp. Clients must treat it as opaque.
		page["nextStartingAfter"] = strconv.Itoa(end)
	}
	writeJSON(w, http.StatusOK, page)
}

// readFails counts a read request and answers it when reads are set to fail.
func (s *Server) readFails(w http.ResponseWriter) bool {
	s.getCalls++
	if s.getStatus == 0 {
		return false
	}
	if s.getStatus == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "30")
	}
	reply(w, s.getStatus, nil)
	return true
}

func paymentURL(id string) string { return "https://fake.mayar.invalid/invoices/" + id }

func reply(w http.ResponseWriter, status int, data any) {
	writeJSON(w, status, map[string]any{"statusCode": status, "messages": http.StatusText(status), "data": data})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
