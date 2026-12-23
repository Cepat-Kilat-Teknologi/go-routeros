# TLS/SSL Certificate Setup (RouterOS)

Both the `api` package (port 8729) and `rest` package (port 443) support TLS-encrypted connections. RouterOS requires a certificate to be configured on the router before TLS services will work. `api-ssl` without a certificate fails the handshake with current TLS clients, including Go's.

The RouterOS user also needs the `api` policy for the `api` package, and the `api` and `rest-api` policies for the `rest` package.

This guide has been tested on:
- **RouterOS 7.15 (stable)**: CHR x86_64
- **RouterOS 6.49.19 (long-term)**: x86
- **RouterOS 7.25.3**: CHR arm64 (API-SSL and REST over HTTPS, RSA and ECDSA)
- **RouterOS 6.49.24**: CHR x86_64 (API-SSL)

## Step 1: Generate a Self-Signed CA Certificate

```routeros
/certificate add name=local-ca common-name=local-ca key-usage=key-cert-sign,crl-sign key-size=2048 days-valid=3650
/certificate sign local-ca ca-crl-host=192.168.88.1
```

Replace `192.168.88.1` with your router's management IP. Wait for signing to complete (`KLAT` flags appear in `/certificate print`).

## Step 2: Generate a Server Certificate

```routeros
/certificate add name=server common-name=server key-size=2048 days-valid=3650 subject-alt-name=IP:192.168.88.1
/certificate sign server ca=local-ca
```

Set `subject-alt-name` to match how clients connect. Use `IP:x.x.x.x` for IP access or `DNS:router.example.com` for DNS access. Multiple SANs are supported: `subject-alt-name=IP:192.168.88.1,DNS:router.local`.

## Step 3: Assign Certificate to Services

```routeros
# API-SSL (port 8729), used by the api package with WithTLS(true)
/ip service set api-ssl certificate=server tls-version=only-1.2

# WWW-SSL (port 443), used by the rest package with an https:// host
/ip service set www-ssl certificate=server tls-version=only-1.2
```

## Step 4: Enable Services

```routeros
/ip service enable api-ssl
/ip service enable www-ssl
```

Verify with:

```routeros
/ip service print
```

## Step 5: Connect with Go

### Verifying the router's certificate

Export the CA certificate on the router:

```routeros
/certificate export-certificate local-ca export-passphrase=""
```

Download the `.crt` file from the router's file system with Winbox or FTP, then
load it into a pool:

```go
caCert, err := os.ReadFile("local-ca.crt")
if err != nil {
    log.Fatal(err)
}
pool := x509.NewCertPool()
if !pool.AppendCertsFromPEM(caCert) {
    log.Fatal("no certificate found in local-ca.crt")
}
tlsConfig := &tls.Config{RootCAs: pool}
```

API Protocol:

```go
client, err := api.Dial("192.168.88.1", "admin", "password",
    api.WithTLSConfig(tlsConfig),
)
```

REST API. The host must start with `https://`; without it the client uses plain
HTTP. `WithHTTPClient` replaces the client's own settings, so set the timeout on
the `http.Client`, and stop redirects so the credentials cannot be resent over
plain HTTP:

```go
client := rest.NewClient("https://192.168.88.1", "admin", "password",
    rest.WithHTTPClient(&http.Client{
        Timeout:   30 * time.Second,
        Transport: &http.Transport{TLSClientConfig: tlsConfig},
        CheckRedirect: func(*http.Request, []*http.Request) error {
            return http.ErrUseLastResponse
        },
    }),
)
```

If the router's certificate comes from a CA your system already trusts, use
`api.WithTLS(true)`, or a plain `rest.NewClient` with an `https://` host.

Apple's [requirements for TLS server certificates](https://support.apple.com/103769)
on macOS and iOS include a validity of 825 days or less. If you rely on the
system trust store there, sign the server certificate with `days-valid=825`.
Loading the CA into `RootCAs` as shown above works with the 3650 days used in
this guide.

### Skipping verification (testing only)

```go
client, err := api.Dial("192.168.88.1", "admin", "password",
    api.WithTLSConfig(&tls.Config{InsecureSkipVerify: true}),
)

restClient := rest.NewClient("https://192.168.88.1", "admin", "password",
    rest.WithInsecureSkipVerify(true),
)
```

## Hardening

Restrict the services by source address:

```routeros
/ip service set api-ssl address=192.168.88.0/24
/ip service set www-ssl address=192.168.88.0/24
```

Once TLS works, disable the plaintext services:

```routeros
/ip service disable api
/ip service disable www
```

On RouterOS v7 you can use ECDSA keys in place of steps 1 and 2. The curve goes
in `key-size`:

```routeros
/certificate add name=local-ca common-name=local-ca key-usage=key-cert-sign,crl-sign key-size=secp384r1 days-valid=3650
/certificate sign local-ca ca-crl-host=192.168.88.1
/certificate add name=server common-name=server key-size=secp384r1 days-valid=3650 subject-alt-name=IP:192.168.88.1
/certificate sign server ca=local-ca
```

## Verify Certificate Status

```routeros
/certificate print detail
```

Expected flags (the legend above the table names each letter):
- CA certificate: `KLAT` (private key, CRL, authority, trusted)
- Server certificate: `KLA` on 6.49.24, `KAI` on 7.25.3 (`I` is issued)
