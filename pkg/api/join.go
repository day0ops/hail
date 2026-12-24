package api

// JoinRequest is the body of join's POST /: the join code from the QR link.
type JoinRequest struct {
	Code string `json:"code"`
}

// RefreshRequest is the body of join's POST /refresh.
type RefreshRequest struct {
	RefreshToken string `json:"refreshToken"`
}

// Guest identifies a guest rider. Name is the display name, "Guest "
// and the first four characters of ID in upper case ("Guest 7F3A"). Tier is
// "standard" or "beta".
type Guest struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Tier string `json:"tier"`
}

// GuestTokens is join's response to a join or a refresh: the guest's
// Keycloak tokens and their lifetimes in seconds.
type GuestTokens struct {
	AccessToken      string `json:"accessToken"`
	RefreshToken     string `json:"refreshToken"`
	ExpiresIn        int    `json:"expiresIn"`
	RefreshExpiresIn int    `json:"refreshExpiresIn"`
	Guest            Guest  `json:"guest"`
}

// JoinCode is the current join code with the link the QR encodes
// (<PUBLIC_URL>/join?code=<code>), the live guest count and the guest cap.
type JoinCode struct {
	Code    string `json:"code"`
	JoinURL string `json:"joinUrl"`
	Guests  int    `json:"guests"`
	Cap     int    `json:"cap"`
}

// GuestsDeleted is the response of join's admin DELETE /guests.
type GuestsDeleted struct {
	Deleted int `json:"deleted"`
}
