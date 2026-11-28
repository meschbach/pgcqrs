package v1

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"path/filepath"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

// DialGRPC creates a client connection using the shared PGCQRS TLS convention.
// PGCQRS_GRPC_CA selects a PEM certificate authority; without it the connection
// is insecure. Callers own the returned connection and must close it.
func DialGRPC(url string) (*grpc.ClientConn, error) {
	var creds credentials.TransportCredentials
	if caFile, has := os.LookupEnv("PGCQRS_GRPC_CA"); has {
		certPath, err := filepath.Abs(caFile)
		if err != nil {
			return nil, err
		}
		cert, err := os.ReadFile(certPath) //nolint:gosec
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(cert) {
			return nil, fmt.Errorf("unable to add certificate to pool")
		}
		creds = credentials.NewTLS(&tls.Config{RootCAs: pool})
	} else {
		creds = insecure.NewCredentials()
	}
	return grpc.NewClient(url, grpc.WithTransportCredentials(creds), grpc.WithStatsHandler(otelgrpc.NewClientHandler()))
}
