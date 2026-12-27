// Package mayar is a client for the parts of the Mayar API that PayRecon uses.
package mayar

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/farelkdhfi/payrecon/internal/logging"
)

var (
	// ErrRejected means Mayar refused the request, so nothing was created.
	ErrRejected = errors.New("mayar rejected the request")
	// ErrNotFound means the invoice does not exist.
	ErrNotFound = errors.New("mayar invoice not found")
	// ErrInconclusive means a search found invoices that might be the right
	// one, but Mayar did not return enough data to tell.
	ErrInconclusive = errors.New("mayar search was inconclusive")
)

// RateLimitError means Mayar answered 429 and did not process the request.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("mayar rate limit reached, retry after %s", e.RetryAfter)
}

const (
	defaultRetryAfter = time.Minute
	maxResponseSize   = 4 << 20
	pageSize          = 50
	maxPages          = 5
	maxCandidates     = 5
)

// Client calls the Mayar API. Its errors never contain response text or full
// URLs, because both can hold customer data.
type Client struct {
	baseURL string
	apiKey  logging.Secret
	http    *http.Client
}

// NewClient returns a Client. timeout limits every single HTTP request.
func NewClient(baseURL string, apiKey logging.Secret, timeout time.Duration) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		http: &http.Client{
			Timeout: timeout,
			// Following a redirect could repeat a create request.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// InvoiceStatus is the state of an invoice at Mayar.
type InvoiceStatus string

// Invoice states. Mayar calls an open invoice "unpaid" in one endpoint and
// "active" in others, so every value except paid and closed counts as open.
const (
	InvoiceOpen   InvoiceStatus = "open"
	InvoicePaid   InvoiceStatus = "paid"
	InvoiceClosed InvoiceStatus = "closed"
)

// Invoice is a Mayar invoice.
type Invoice struct {
	ID            string
	TransactionID string
	PaymentURL    string
	Status        InvoiceStatus
	AmountIDR     int64
}

// NewInvoice describes the invoice to create.
type NewInvoice struct {
	PaymentID   string
	Reference   string
	AmountIDR   int64
	Description string
	Name        string
	Email       string
	Mobile      string
	ExpiresAt   time.Time
}

// extraData links an invoice back to a payment. The field names come from
// Mayar's own example, because its documentation does not say whether other
// names are accepted.
type extraData struct {
	PaymentID string `json:"noCustomer"`
	Reference string `json:"idProd"`
}

// CreateInvoice asks Mayar for a new invoice. ErrRejected and RateLimitError
// mean that no invoice was created. After any other error the invoice may or
// may not exist, so the caller must not simply try again.
func (c *Client) CreateInvoice(ctx context.Context, in NewInvoice) (Invoice, error) {
	type item struct {
		Quantity    int    `json:"quantity"`
		Rate        int64  `json:"rate"`
		Description string `json:"description"`
	}
	body := struct {
		Name        string    `json:"name"`
		Email       string    `json:"email"`
		Mobile      string    `json:"mobile"`
		Description string    `json:"description"`
		ExpiredAt   string    `json:"expiredAt"`
		Items       []item    `json:"items"`
		ExtraData   extraData `json:"extraData"`
	}{
		Name:        in.Name,
		Email:       in.Email,
		Mobile:      in.Mobile,
		Description: in.Description,
		ExpiredAt:   in.ExpiresAt.UTC().Format("2006-01-02T15:04:05.000Z"),
		Items:       []item{{Quantity: 1, Rate: in.AmountIDR, Description: in.Description}},
		ExtraData:   extraData{PaymentID: in.PaymentID, Reference: in.Reference},
	}
	var out struct {
		Data struct {
			ID            string `json:"id"`
			TransactionID string `json:"transactionId"`
			Link          string `json:"link"`
		} `json:"data"`
	}
	err := c.do(ctx, http.MethodPost, "/hl/v2/invoices/create", nil, body, &out)
	if errors.Is(err, ErrNotFound) {
		// Mayar answers 404 when it could not create the customer.
		return Invoice{}, ErrRejected
	}
	if err != nil {
		return Invoice{}, err
	}
	if out.Data.ID == "" || out.Data.Link == "" {
		return Invoice{}, errors.New("mayar create response has no invoice ID or link")
	}
	return Invoice{
		ID:            out.Data.ID,
		TransactionID: out.Data.TransactionID,
		PaymentURL:    out.Data.Link,
		Status:        InvoiceOpen,
		AmountIDR:     in.AmountIDR,
	}, nil
}

type transaction struct {
	ExtraData *extraData `json:"extraData"`
}

// linkedTo reports whether a transaction belongs to the payment. known is
// false when Mayar returned no extra data at all.
func linkedTo(transactions []transaction, paymentID string) (match, known bool) {
	for _, t := range transactions {
		if t.ExtraData == nil || t.ExtraData.PaymentID == "" {
			continue
		}
		known = true
		if t.ExtraData.PaymentID == paymentID {
			return true, true
		}
	}
	return false, known
}

type invoiceDetail struct {
	ID            string        `json:"id"`
	Amount        int64         `json:"amount"`
	Status        string        `json:"status"`
	TransactionID string        `json:"transactionId"`
	PaymentURL    string        `json:"paymentUrl"`
	Transactions  []transaction `json:"transactions"`
}

func (d invoiceDetail) invoice() Invoice {
	status := InvoiceOpen
	switch strings.ToLower(d.Status) {
	case "paid":
		status = InvoicePaid
	case "closed":
		status = InvoiceClosed
	}
	return Invoice{
		ID:            d.ID,
		TransactionID: d.TransactionID,
		PaymentURL:    d.PaymentURL,
		Status:        status,
		AmountIDR:     d.Amount,
	}
}

// GetInvoice returns the current state of an invoice.
func (c *Client) GetInvoice(ctx context.Context, id string) (Invoice, error) {
	d, err := c.detail(ctx, id)
	if err != nil {
		return Invoice{}, err
	}
	return d.invoice(), nil
}

func (c *Client) detail(ctx context.Context, id string) (invoiceDetail, error) {
	var out struct {
		Data invoiceDetail `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/hl/v2/invoices/"+url.PathEscape(id), nil, nil, &out); err != nil {
		return invoiceDetail{}, err
	}
	if out.Data.ID == "" || out.Data.Status == "" {
		return invoiceDetail{}, errors.New("mayar detail response has no invoice ID or status")
	}
	return out.Data, nil
}

// Search describes the payment whose invoice is missing.
type Search struct {
	PaymentID    string
	Email        string
	AmountIDR    int64
	CreatedAfter time.Time
}

// FindInvoice looks for an invoice whose ID was never received. It returns
// ErrNotFound only when Mayar's answer rules the invoice out.
func (c *Client) FindInvoice(ctx context.Context, s Search) (Invoice, error) {
	query := url.Values{"email": {s.Email}, "limit": {strconv.Itoa(pageSize)}}
	var candidates []string
	for page := 1; ; page++ {
		var out struct {
			Data []struct {
				ID           string        `json:"id"`
				Amount       int64         `json:"amount"`
				CreatedAt    int64         `json:"createdAt"`
				Transactions []transaction `json:"transactions"`
			} `json:"data"`
			HasMore bool    `json:"hasMore"`
			Next    *string `json:"nextStartingAfter"`
		}
		// Mayar answers 404 when the customer has no record at all.
		if err := c.do(ctx, http.MethodGet, "/hl/v2/invoices/filter", query, nil, &out); err != nil {
			return Invoice{}, err
		}
		for _, item := range out.Data {
			match, known := linkedTo(item.Transactions, s.PaymentID)
			if match {
				return c.GetInvoice(ctx, item.ID)
			}
			if !known && item.Amount == s.AmountIDR && item.CreatedAt >= s.CreatedAfter.UnixMilli() {
				candidates = append(candidates, item.ID)
			}
		}
		if !out.HasMore || out.Next == nil {
			break
		}
		if page == maxPages {
			return Invoice{}, ErrInconclusive
		}
		query.Set("startingAfter", *out.Next)
	}

	// The list can leave extra data out, so look closer at likely invoices.
	if len(candidates) > maxCandidates {
		return Invoice{}, ErrInconclusive
	}
	inconclusive := false
	for _, id := range candidates {
		d, err := c.detail(ctx, id)
		if err != nil {
			return Invoice{}, err
		}
		match, known := linkedTo(d.Transactions, s.PaymentID)
		if match {
			return d.invoice(), nil
		}
		inconclusive = inconclusive || !known
	}
	if inconclusive {
		return Invoice{}, ErrInconclusive
	}
	return Invoice{}, ErrNotFound
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode mayar request: %w", err)
		}
		body = bytes.NewReader(data)
	}
	target := c.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return errors.New("build mayar request")
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey.Reveal())
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	res, err := c.http.Do(req)
	if err != nil {
		// url.Error prints the full URL, and the query holds an email address.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}
		return fmt.Errorf("call mayar: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseSize))
	if err != nil {
		return fmt.Errorf("read mayar response: %w", err)
	}

	// Mayar repeats the status inside the body, and the two can differ.
	var envelope struct {
		StatusCode int `json:"statusCode"`
	}
	decodeErr := json.Unmarshal(data, &envelope)
	status := res.StatusCode
	if status == http.StatusOK && decodeErr == nil && envelope.StatusCode != 0 {
		status = envelope.StatusCode
	}
	if err := statusError(status, res.Header); err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		// The error can quote the response, so it is not wrapped.
		return errors.New("mayar response is not the expected JSON")
	}
	return nil
}

func statusError(status int, header http.Header) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusTooManyRequests:
		return &RateLimitError{RetryAfter: retryAfter(header)}
	case status == http.StatusNotFound:
		return ErrNotFound
	case status == http.StatusRequestTimeout, status == http.StatusConflict:
		// Neither rules out that an invoice exists.
		return fmt.Errorf("mayar answered with status %d", status)
	case status >= 400 && status < 500:
		return fmt.Errorf("%w with status %d", ErrRejected, status)
	default:
		return fmt.Errorf("mayar answered with status %d", status)
	}
}

func retryAfter(header http.Header) time.Duration {
	seconds, err := strconv.Atoi(header.Get("Retry-After"))
	if err != nil || seconds <= 0 {
		return defaultRetryAfter
	}
	return min(time.Duration(seconds)*time.Second, time.Hour)
}
