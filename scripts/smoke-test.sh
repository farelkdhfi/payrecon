#!/usr/bin/env bash
# Creates and pays a payment on the running Compose stack.
set -euo pipefail

base=http://localhost:8080
reference="smoke-$(date +%s)"

key=$(docker compose run --rm --no-deps app create-client "$reference" http://localhost:3000/hook | sed -n 's/^api_key: //p')

payment=$(curl --fail --silent --show-error "$base/v1/payments" \
  -H "Authorization: Bearer $key" \
  -H "Idempotency-Key: $reference" \
  -d '{
    "reference": "'"$reference"'",
    "amount_idr": 17999,
    "description": "Smoke test",
    "customer": {"name": "Test", "email": "test@example.com", "mobile": "081234567890"}
  }')
echo "$payment" | jq --exit-status '.status == "pending" and .payment_url != null' > /dev/null
echo "payment created: $(echo "$payment" | jq --raw-output .id)"

# Pay the invoice at the fake Mayar server, which then sends the webhook.
id=$(echo "$payment" | jq --raw-output .id)
invoice=$(echo "$payment" | jq --raw-output '.payment_url | split("/") | last')
curl --fail --silent --show-error --request POST "http://localhost:9090/fake/invoices/$invoice/pay"

for _ in $(seq 20); do
  status=$(curl --fail --silent --show-error "$base/v1/payments/$id" -H "Authorization: Bearer $key" | jq --raw-output .status)
  if [ "$status" = paid ]; then
    echo "payment settled"
    exit 0
  fi
  sleep 1
done
echo "payment is still $status" >&2
exit 1
