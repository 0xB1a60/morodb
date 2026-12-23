package mcp

import (
	"context"

	"github.com/0xB1a60/morodb/pkg/morodb"
)

type SettingsOutput struct {
	Compression bool `json:"compression"`
	BlockIndex  bool `json:"block_index"`

	NextCompression *bool `json:"next_compression,omitempty" jsonschema:"requested value which is not applied yet"`
	NextBlockIndex  *bool `json:"next_block_index,omitempty" jsonschema:"requested value which is not applied yet"`
}

func (t *tools) getSettings(ctx context.Context, _ EmptyInput) (*SettingsOutput, error) {
	settings, err := t.db.GetSettings(ctx)
	if err != nil {
		return nil, err
	}

	return &SettingsOutput{
		Compression:     settings.Compression,
		BlockIndex:      settings.BlockIndex,
		NextCompression: settings.NextCompression,
		NextBlockIndex:  settings.NextBlockIndex,
	}, nil
}

type SetSettingsInput struct {
	Compression *bool `json:"compression,omitempty"`
	BlockIndex  *bool `json:"block_index,omitempty"`
}

func (t *tools) setSettings(ctx context.Context, in SetSettingsInput) (*VersionOutput, error) {
	var opts []morodb.SettingsChangeOption
	if in.Compression != nil {
		opts = append(opts, morodb.WithSettingCompression(*in.Compression))
	}
	if in.BlockIndex != nil {
		opts = append(opts, morodb.WithSettingBlockIndex(*in.BlockIndex))
	}

	res, err := t.db.SetSettings(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return &VersionOutput{Version: res.Version}, nil
}
