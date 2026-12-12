package api

// ChargeRequest is the body of the payment provider's POST /charges. The
// charge is idempotent per Idempotency-Key header.
type ChargeRequest struct {
	AmountCents int64  `json:"amountCents"`
	Currency    string `json:"currency"`
}

// ChargeResponse is the payment provider's POST /charges success response.
type ChargeResponse struct {
	ProviderRef string `json:"providerRef"`
}
