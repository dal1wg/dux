package gateway

import (
	"crypto/tls"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"dux/internal/mtls"
)

// ServerTLSConfig loads the gateway server key pair and client CA for mTLS.
func ServerTLSConfig(certFile, keyFile, clientCAFile string) (*tls.Config, error) {
	return mtls.ServerConfig(certFile, keyFile, clientCAFile)
}

// ClientTLSConfig builds the minion mTLS client configuration.
func ClientTLSConfig(certFile, keyFile, caFile, serverName string) (*tls.Config, error) {
	return mtls.ClientConfig(certFile, keyFile, caFile, serverName)
}

func timestamp(t time.Time) *timestamppb.Timestamp {
	return timestamppb.New(t.UTC())
}
