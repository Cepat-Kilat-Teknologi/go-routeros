// Command tls connects to the API-SSL service (port 8729) and verifies the
// router's certificate.
//
// With -ca, the certificate must be signed by that CA, for example the
// local-ca exported as described in docs/TLS_SETUP.md. Without -ca, the
// system's trusted CAs are used.
//
//	go run ./example/api/tls -ca local-ca.crt
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api"
)

func main() {
	addr := flag.String("addr", "192.168.88.1", "router address; port 8729 is added if missing")
	caFile := flag.String("ca", "", "PEM file of the CA that signed the router's certificate")
	flag.Parse()

	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if *caFile != "" {
		pem, err := os.ReadFile(*caFile)
		if err != nil {
			log.Fatal(err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			log.Fatalf("no certificate found in %s", *caFile)
		}
		cfg.RootCAs = pool
	}

	client, err := api.Dial(*addr, "admin", "",
		api.WithTLSConfig(cfg),
		api.WithTimeout(10*time.Second),
	)
	if err != nil {
		log.Fatal("TLS connection failed: ", err)
	}
	defer client.Close()

	reply, err := client.Auth(context.Background())
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println("Connected over TLS")
	for _, re := range reply.Re {
		fmt.Printf("  Board:    %s\n", re.Map["board-name"])
		fmt.Printf("  Version:  %s\n", re.Map["version"])
		fmt.Printf("  Platform: %s\n", re.Map["platform"])
		fmt.Printf("  Uptime:   %s\n", re.Map["uptime"])
	}
}
