// Command reconnect polls a router every few seconds and keeps going when the
// router reboots or the network drops. Run it, then restart the router or
// disable and enable the api service, and watch it reconnect.
package main

import (
	"context"
	"log"
	"time"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api"
)

func main() {
	client, err := api.Dial("192.168.88.1", "admin", "",
		api.WithTimeout(5*time.Second),
		api.WithReconnect(true),
		api.WithOnReconnect(func() { log.Println("reconnected") }),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	for range time.Tick(3 * time.Second) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		reply, err := client.Print(ctx, "/system/resource",
			api.WithProplist("uptime", "cpu-load"),
		)
		cancel()
		if err != nil {
			// The command that was running when the link dropped fails, and
			// so do calls while the router is still unreachable. The client
			// dials again by itself; just try again later.
			log.Println("error:", err)
			continue
		}
		re := reply.Re[0].Map
		log.Printf("uptime %s, cpu %s%%", re["uptime"], re["cpu-load"])
	}
}
