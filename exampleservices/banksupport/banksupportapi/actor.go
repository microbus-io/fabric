package banksupportapi

// Actor is the signed-in customer, with the claims of the access token that the microservice reads.
type Actor struct {
	Subject string   `json:"sub"`
	Name    string   `json:"name"`
	Roles   []string `json:"roles"`
}
