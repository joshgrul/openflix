package main

import (
	"log"

	"github.com/joshgrul/openflix/app"
)

var version = "1.0.0"

func main() {
	if err := app.Run(app.Options{Edition: "openflix", Name: "OpenFlix", Version: version, Port: 8096}); err != nil {
		log.Fatal(err)
	}
}
