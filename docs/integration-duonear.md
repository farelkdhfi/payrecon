# How Duonear uses PayRecon

Duonear is the first client. The connection is part of its code and is switched off until `PAYMENT_BACKEND=payrecon` is set. Its [payment guide](https://github.com/farelkdhfi/duonear/blob/main/docs/payments.md) covers the flow, settings, switchover and known limits.

## Who does what

| Duonear | PayRecon |
|---|---|
| Login, plan prices, downgrade rules | Mayar invoices |
| The `payments` row and its `order_id` | Webhooks, verification, and polling |
| `activate_paid_plan` | Telling Duonear about the result |

`order_id` connects both sides. Duonear sends it as `reference` and as `Idempotency-Key`.

## Where to look in Duonear

| File | Content |
|---|---|
| `src/lib/payrecon/client.ts` | Creates payments and decides what an unclear answer means |
| `src/lib/payrecon/signature.ts` | Checks the signature and age of an event |
| `src/app/api/webhooks/payrecon/route.ts` | Applies events to orders |
| `src/tests/integration/payrecon.test.ts` | Runs both applications together |

Register it with this callback URL:

```sh
payrecon create-client duonear https://<duonear-domain>/api/webhooks/payrecon
```

## Rules for any client

- **Repeat a create request with the same key and body** after a timeout, a 429 or a 5xx answer. Do not mark the order as failed, because the invoice may exist.
- **A payment without `payment_url` is still open.** The link follows in a `payment.pending` event.
- **Check the signature against the raw body**, before parsing it. To test the check, use this known value:

  | Input | Value |
  |---|---|
  | Secret | `secret` |
  | Timestamp | `1700000000` |
  | Body | `{"id":"1"}` |
  | Signature | `v1=086f6aff7bd084c98679825129c5a64dbad88c760016d6d2c0fb123f27951d54` |

- **Expect events more than once and out of order.** Duonear changes only pending orders, and its activation function returns early for a paid one. An effect that is not repeatable, such as an email, needs the event ID with a unique constraint.
- **Accept a late payment.** `payment.paid` can follow `payment.expired` or `payment.failed`.
- **Answer 2xx only after the change is saved.** Other answers are retried for about a day, and then the event is marked `dead`.
