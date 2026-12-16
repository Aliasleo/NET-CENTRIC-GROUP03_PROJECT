package backend

import (
	"context"
	"fmt"
	"net/http"
	"time"

	pb "mangahub/gen/catalogpb"
	"mangahub/internal/protocol"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

type CatalogClient interface {
	SearchManga(ctx context.Context, query, genre string) ([]protocol.MangaDTO, error)
	GetManga(ctx context.Context, id string) (protocol.MangaDTO, error)
	UpdateChapters(ctx context.Context, id string, totalChapters int32) (protocol.MangaDTO, error)
	Close() error
}

type GRPCCatalogClient struct {
	conn    *grpc.ClientConn
	client  pb.MangaCatalogClient
	timeout time.Duration
}

func NewGRPCCatalogClient(addr string, timeout time.Duration) (*GRPCCatalogClient, error) {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("create gRPC catalog client: %w", err)
	}
	return &GRPCCatalogClient{
		conn:    conn,
		client:  pb.NewMangaCatalogClient(conn),
		timeout: timeout,
	}, nil
}

func (c *GRPCCatalogClient) Close() error {
	return c.conn.Close()
}

func (c *GRPCCatalogClient) SearchManga(ctx context.Context, query, genre string) ([]protocol.MangaDTO, error) {
	rpcCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	resp, err := c.client.SearchManga(rpcCtx, &pb.SearchMangaRequest{
		Query: query,
		Genre: genre,
	})
	if err != nil {
		return nil, err
	}

	items := make([]protocol.MangaDTO, 0, len(resp.GetManga()))
	for _, m := range resp.GetManga() {
		items = append(items, protoToDTO(m))
	}
	return items, nil
}

func (c *GRPCCatalogClient) GetManga(ctx context.Context, id string) (protocol.MangaDTO, error) {
	rpcCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	resp, err := c.client.GetManga(rpcCtx, &pb.GetMangaRequest{Id: id})
	if err != nil {
		return protocol.MangaDTO{}, err
	}
	return protoToDTO(resp.GetManga()), nil
}

func (c *GRPCCatalogClient) UpdateChapters(ctx context.Context, id string, totalChapters int32) (protocol.MangaDTO, error) {
	rpcCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	resp, err := c.client.UpdateChapters(rpcCtx, &pb.UpdateChaptersRequest{
		Id:            id,
		TotalChapters: totalChapters,
	})
	if err != nil {
		return protocol.MangaDTO{}, err
	}
	return protoToDTO(resp.GetManga()), nil
}

func protoToDTO(m *pb.Manga) protocol.MangaDTO {
	if m == nil {
		return protocol.MangaDTO{}
	}
	genres := m.GetGenres()
	if genres == nil {
		genres = []string{}
	}
	return protocol.MangaDTO{
		ID:            m.GetId(),
		Title:         m.GetTitle(),
		Author:        m.GetAuthor(),
		Genres:        genres,
		Status:        m.GetStatus(),
		TotalChapters: m.GetTotalChapters(),
		Description:   m.GetDescription(),
	}
}

// MapGRPCError translates gRPC status codes into deterministic HTTP status codes and messages.
func MapGRPCError(err error) (int, string) {
	st, ok := status.FromError(err)
	if !ok {
		return http.StatusServiceUnavailable, "catalog service unavailable"
	}

	switch st.Code() {
	case codes.InvalidArgument:
		return http.StatusBadRequest, st.Message()
	case codes.NotFound:
		return http.StatusNotFound, st.Message()
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled:
		return http.StatusServiceUnavailable, "catalog service unavailable"
	default:
		return http.StatusInternalServerError, "catalog service error"
	}
}
