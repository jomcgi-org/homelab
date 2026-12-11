// Command migrationlist prints the connector's SQL filenames in apply order.
package main

import (
	"fmt"
	"log"

	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
)

func main() {
	versions, err := migrations.Versions()
	if err != nil {
		log.Fatal(err)
	}
	for _, version := range versions {
		fmt.Println(version + ".sql")
	}
}
