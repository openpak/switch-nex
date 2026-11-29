package coredatastore

import (
	"context"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/openpak/switch-nex/internal/lb"
	tspb "github.com/openpak/switch-nex/internal/titlestoragepb"
)

// maxRecv raises the gRPC receive cap above the 4 MiB default so large ListObjects pages fit.
const maxRecv = 16 << 20

// DialTitleStorage connects the core title-storage gRPC service with x-internal-key authentication.
func DialTitleStorage(addr, key string, extra ...grpc.DialOption) (tspb.TitleStorageClient, *grpc.ClientConn, error) {
	if addr == "" || key == "" {
		return nil, nil, fmt.Errorf("coredatastore: title-storage address and key are required (%q)", addr)
	}
	opts := append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxRecv)),
		grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, inv grpc.UnaryInvoker, o ...grpc.CallOption) error {
			return inv(metadata.AppendToOutgoingContext(ctx, "x-internal-key", key), method, req, reply, cc, o...)
		}),
	}, extra...)
	cc, err := grpc.NewClient(addr, opts...)
	if err != nil {
		return nil, nil, err
	}
	return tspb.NewTitleStorageClient(cc), cc, nil
}

// Dial connects title-storage and the account core Links service and returns a Store.
func Dial(cfg Config, tsAddr, tsKey, coreAddr, coreKey string) (*Store, error) {
	ts, cc, err := DialTitleStorage(tsAddr, tsKey)
	if err != nil {
		return nil, err
	}
	ids, err := lb.DialIdentity(coreAddr, coreKey)
	if err != nil {
		_ = cc.Close()
		return nil, fmt.Errorf("coredatastore: account core: %w", err)
	}
	return &Store{
		Cfg: cfg,
		TS:  ts,
		IDs: ids,
	}, nil
}
