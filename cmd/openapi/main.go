// Command openapi writes the specification used by the running HTTP server.
package main

import (
	"encoding/json"
	"log"
	"os"

	"github.com/fabsau/sweeparr/internal/api"
)

func main() {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(api.OpenAPISpec("")); err != nil {
		log.Fatal(err)
	}
}
