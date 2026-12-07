package main

import (
	"encoding/json"
	"log"
	"os"

	"golang.org/x/crypto/bcrypt"
)

func main() {
	password := os.Getenv("MANTIS_PILOT_BROWSER_PASSWORD")
	if password == "" {
		log.Fatal("browser fixture password required")
	}
	verifier, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	if err != nil {
		log.Fatal(err)
	}
	account := map[string]any{
		"id":           "fixture-pilot",
		"username":     "pilot",
		"display_name": "Pilot Reporter",
		"bcrypt":       string(verifier),
		"enabled":      true,
	}
	if err := json.NewEncoder(os.Stdout).Encode([]map[string]any{account}); err != nil {
		log.Fatal(err)
	}
}
