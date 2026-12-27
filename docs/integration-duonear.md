# Connecting Duonear to PayRecon

This guide describes the changes Duonear needs. None of them has been made, and the examples have not run inside Duonear. They follow its code at commit `e9b2c26`.

## Who does what

| Duonear | PayRecon |
|---|---|
| Login, plan prices, downgrade rules | Mayar invoices |
| The `payments` row and `order_id` | Webhooks, verification, and polling |
| `activate_paid_plan` | Telling Duonear about the result |

`order_id` connects both sides. Duonear sends it as `reference`.

## 1. Set up

Register Duonear and store the printed values as server-side environment variables:

```sh
payrecon create-client duonear https://<duonear-domain>/api/payrecon
```

| Variable | Value |
|---|---|
| `PAYRECON_URL` | Base URL of PayRecon |
| `PAYRECON_API_KEY` | `api_key` from the command |
| `PAYRECON_SIGNING_SECRET` | `signing_secret` from the command |

None of them may start with `NEXT_PUBLIC_`.

## 2. Create payments through PayRecon

In `src/app/api/payments/create/route.ts`, keep every check and the insert into `payments`. Replace `createMayarInvoice` with this call:

```ts
const res = await fetch(`${process.env.PAYRECON_URL}/v1/payments`, {
  method: 'POST',
  headers: {
    Authorization: `Bearer ${process.env.PAYRECON_API_KEY}`,
    'Idempotency-Key': orderId,
    'Content-Type': 'application/json',
  },
  body: JSON.stringify({
    reference: orderId,
    amount_idr: amount,
    description: `Langganan ${PLANS[plan]} (30 hari)`,
    customer: { name, email: user.email, mobile: phone },
    expires_at: expiresAt.toISOString(),
  }),
  signal: AbortSignal.timeout(20_000),
  cache: 'no-store',
})
```

Handle the outcome like this:

| Outcome | What Duonear does |
|---|---|
| 201 with `status: "pending"` | Save `payment_url` and return it |
| 201 with `creating` or `invoice_unknown` | Keep the order `pending` and return `payment_url: null` |
| 201 with `status: "failed"` | Mark the order `failed`. The customer can start a new order |
| Timeout or 5xx | Send the same request again with the same key and body. Keep the order `pending` if that fails too |
| Other 4xx | Mark the order `failed` and log `error.code` |

**The missing link needs a UI change.** `checkout-panel.tsx` opens `payment_url` right away. When it is `null`, the panel should show a waiting state and open the link after the status request returns it.

Two clicks at the same moment create two order IDs, which PayRecon sees as two payments. A partial unique index in Duonear prevents that, for example on `(user_id, plan_type)` where `status = 'pending'`. Orders past their deadline have to leave `pending` first, or the index blocks new ones.

## 3. Receive events

Add `src/app/api/payrecon/route.ts`:

```ts
import { createHmac, timingSafeEqual } from 'node:crypto'
import { createAdminClient } from '@/lib/supabase/admin'

export const dynamic = 'force-dynamic'

const MAX_AGE_SECONDS = 300

export function isValidSignature(secret: string, timestamp: string, body: string, signature: string, now = Date.now()) {
  if (!secret || !/^\d+$/.test(timestamp)) return false
  if (Math.abs(now / 1000 - Number(timestamp)) > MAX_AGE_SECONDS) return false
  const expected = Buffer.from('v1=' + createHmac('sha256', secret).update(`${timestamp}.${body}`).digest('hex'))
  const received = Buffer.from(signature)
  return expected.length === received.length && timingSafeEqual(expected, received)
}

export async function POST(req: Request) {
  const body = await req.text() // The signature covers the raw body, so do not parse it first.
  const valid = isValidSignature(
    process.env.PAYRECON_SIGNING_SECRET ?? '',
    req.headers.get('x-payrecon-timestamp') ?? '',
    body,
    req.headers.get('x-payrecon-signature') ?? '',
  )
  if (!valid) return new Response(null, { status: 401 })

  const { type, data } = JSON.parse(body)
  const admin = createAdminClient()
  const { data: payment, error } = await admin
    .from('payments')
    .select('id, amount')
    .eq('order_id', data.reference)
    .maybeSingle()
  if (error) return new Response(null, { status: 500 })
  if (!payment) return new Response(null, { status: 404 })

  if (type === 'payment.paid') {
    if (data.paid_amount_idr < payment.amount) return new Response(null, { status: 422 })
    const { error } = await admin.rpc('activate_paid_plan', { p_payment_id: payment.id })
    return new Response(null, { status: error ? 500 : 204 })
  }

  // The status filter keeps an event that arrives late from undoing a paid order.
  const pending = (values: object) =>
    admin.from('payments').update(values).eq('id', payment.id).eq('status', 'pending')

  let result: { error: unknown } = { error: null }
  if (type === 'payment.pending') result = await pending({ payment_url: data.payment_url })
  if (type === 'payment.expired') result = await pending({ status: 'expired' })
  if (type === 'payment.failed') result = await pending({ status: 'failed' })
  if (type === 'payment.needs_review') console.warn('[payrecon] needs review:', data.reference)
  return new Response(null, { status: result.error ? 500 : 204 })
}
```

Next.js allows only certain exports in a route file, so move `isValidSignature` to a file such as `src/lib/payrecon/signature.ts`.

**Why there is no table of processed event IDs:** `activate_paid_plan` locks the payment row and returns early when it is already paid. The other updates have the same result when they run twice. Side effects that must happen once, such as an email, do need to store the event ID with a unique constraint.

**Why a late payment works:** `activate_paid_plan` accepts orders that are `expired` or `failed`, so `payment.paid` still activates the plan.

**A case to plan for:** `activate_paid_plan` raises `RELATIONSHIP_GONE` when the relationship was deleted. PayRecon then retries for about a day and marks the event `dead`. Someone has to decide about a refund, so Duonear should log this error clearly.

To test the signature check, use this known value:

| Input | Value |
|---|---|
| Secret | `secret` |
| Timestamp | `1700000000` |
| Body | `{"id":"1"}` |
| Signature | `v1=086f6aff7bd084c98679825129c5a64dbad88c760016d6d2c0fb123f27951d54` |

## 4. Simplify the status route

`src/app/api/payments/[orderId]/status/route.ts` no longer needs `settlePayment`. It can return the row from Supabase, because events keep it up to date.

## 5. Switch over

Mayar's API describes one webhook URL for the account, so the webhook moves from Duonear to PayRecon at one moment.

1. Test the whole flow with the Mayar sandbox and a preview deployment of Duonear.
2. Deploy both code paths behind a server-side flag.
3. Turn the flag on for new orders, and change the webhook URL at Mayar to `https://<payrecon-domain>/webhooks/mayar?token=<token>`.
4. Keep the old settlement code while orders from before the switch are open. They last 24 hours, but Duonear only settles them when the status page is opened. Call `settlePayment` once for each remaining one.
5. Webhooks for old orders appear in PayRecon as `unmatched`. That is expected during this period.
6. Remove the old Mayar code and `MAYAR_*` variables from Duonear.

To go back, turn the flag off and restore the old webhook URL. PayRecon keeps polling the payments that it created and still sends their events, so leave the callback route in place.

Both apps share Mayar's rate limit while they use the same API key.
