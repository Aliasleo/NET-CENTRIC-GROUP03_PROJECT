package catalog

import (
	"context"
	"errors"
	"log"
	"strings"

	pb "mangahub/gen/catalogpb"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Server struct {
	pb.UnimplementedMangaCatalogServer
	store *Store
}

func NewServer(store *Store) *Server {
	return &Server{store: store}
}

func (s *Server) SearchManga(ctx context.Context, req *pb.SearchMangaRequest) (*pb.SearchMangaResponse, error) {
	items, err := s.store.Search(ctx, req.GetQuery(), req.GetGenre())
	if err != nil {
		return nil, mapDBError(ctx, "SearchManga", err)
	}

	resp := &pb.SearchMangaResponse{
		Manga: make([]*pb.Manga, 0, len(items)),
		Total: int32(len(items)),
	}
	for _, m := range items {
		resp.Manga = append(resp.Manga, toProto(m))
	}
	return resp, nil
}

func (s *Server) GetManga(ctx context.Context, req *pb.GetMangaRequest) (*pb.GetMangaResponse, error) {
	id := strings.TrimSpace(req.GetId())
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "manga id is required")
	}

	m, err := s.store.GetByID(ctx, id)
	if err != nil {
		return nil, mapDBError(ctx, "GetManga", err)
	}
	return &pb.GetMangaResponse{Manga: toProto(m)}, nil
}

func (s *Server) UpdateChapters(ctx context.Context, req *pb.UpdateChaptersRequest) (*pb.UpdateChaptersResponse, error) {
	id := strings.TrimSpace(req.GetId())
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "manga id is required")
	}
	if req.GetTotalChapters() <= 0 {
		return nil, status.Error(codes.InvalidArgument, "total_chapters must be greater than 0")
	}

	updated, err := s.store.UpdateChapters(ctx, id, req.GetTotalChapters())
	if err != nil {
		return nil, mapDBError(ctx, "UpdateChapters", err)
	}
	return &pb.UpdateChaptersResponse{Manga: toProto(updated)}, nil
}

func toProto(m Manga) *pb.Manga {
	return &pb.Manga{
		Id:            m.ID,
		Title:         m.Title,
		Author:        m.Author,
		Genres:        m.Genres,
		Status:        m.Status,
		TotalChapters: m.TotalChapters,
		Description:   m.Description,
	}
}

func mapDBError(ctx context.Context, op string, err error) error {
	if errors.Is(err, ErrNotFound) {
		return status.Error(codes.NotFound, "manga not found")
	}
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	log.Printf("[catalog] %s database error: %v", op, err)
	return status.Error(codes.Internal, "internal catalog error")
}
