package service

import (
	"context"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
	"github.com/0xB1a60/morodb/pkg/morodb"
)

func (s *Service) GetSettings(ctx context.Context, _ *morodbv1.GetSettingsRequest) (*morodbv1.GetSettingsResponse, error) {
	settings, err := s.db.GetSettings(ctx)
	if err != nil {
		return nil, err
	}

	return &morodbv1.GetSettingsResponse{
		Compression:     settings.Compression,
		BlockIndex:      settings.BlockIndex,
		NextCompression: settings.NextCompression,
		NextBlockIndex:  settings.NextBlockIndex,
	}, nil
}

func (s *Service) SetSettings(ctx context.Context, req *morodbv1.SetSettingsRequest) (*morodbv1.SetSettingsResponse, error) {
	var opts []morodb.SettingsChangeOption
	if req.Compression != nil {
		opts = append(opts, morodb.WithSettingCompression(req.GetCompression()))
	}

	if req.BlockIndex != nil {
		opts = append(opts, morodb.WithSettingBlockIndex(req.GetBlockIndex()))
	}

	res, err := s.db.SetSettings(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return &morodbv1.SetSettingsResponse{Version: res.Version}, nil
}
