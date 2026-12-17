package api_test

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api"
)

func ExampleDial() {
	client, err := api.Dial("192.168.88.1", "admin", "")
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	reply, err := client.Print(context.Background(), "/ip/address",
		api.WithProplist("address", "interface"),
	)
	if err != nil {
		log.Fatal(err)
	}

	for _, re := range reply.Re {
		fmt.Printf("%s on %s\n", re.Map["address"], re.Map["interface"])
	}
}

func ExampleClient_Print() {
	client, err := api.Dial("192.168.88.1", "admin", "")
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	// Print with query: find ether OR vlan interfaces
	reply, err := client.Print(context.Background(), "/interface",
		api.WithProplist("name", "type"),
		api.WithQuery("?type=ether", "?type=vlan", "?#|"),
	)
	if err != nil {
		log.Fatal(err)
	}

	for _, re := range reply.Re {
		fmt.Printf("%s (%s)\n", re.Map["name"], re.Map["type"])
	}
}

func ExampleDeviceError() {
	client, err := api.Dial("192.168.88.1", "admin", "")
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	_, err = client.Print(context.Background(), "/nonexistent")
	if err != nil {
		if de, ok := err.(*api.DeviceError); ok {
			fmt.Printf("Category: %d, Message: %s\n", de.Category, de.Message)
		}
	}
}

func ExampleWithReconnect() {
	// One client for the life of the program. After the router reboots or
	// the link drops, the next command dials and logs in again.
	client, err := api.Dial("192.168.88.1", "admin", "",
		api.WithReconnect(true),
		api.WithOnReconnect(func() { log.Println("reconnected") }),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	ctx := context.Background()
	for {
		reply, err := client.Print(ctx, "/ppp/active", api.WithProplist("name"))
		if err != nil {
			// The command that was running when the link dropped fails
			// and is not sent again. Try again later; the client
			// reconnects by itself.
			log.Println(err)
		} else {
			fmt.Println(len(reply.Re), "active sessions")
		}
		time.Sleep(5 * time.Second)
	}
}
