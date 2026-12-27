#!/usr/bin/env bash
# Creates a payment on the running Compose stack and checks its status.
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
