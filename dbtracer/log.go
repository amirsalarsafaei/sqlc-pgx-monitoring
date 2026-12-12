package dbtracer

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
)

func (dt *dbTracer) log(ctx context.Context, msg string, err error, attrs ...slog.Attr) {
	level := slog.LevelInfo
	if err != nil {
		level = slog.LevelError
		attrs = append(attrs, slog.String("error", err.Error()))
	}

	dt.logger.LogAttrs(ctx, level, msg, attrs...)
}

func (dt *dbTracer) appendQueryArgs(attrs []slog.Attr, args []any) []slog.Attr {
	if !dt.logArgs {
		return attrs
	}
	values := make([]any, len(args))
	for i, arg := range args {
		values[i] = formatLogArg(arg, dt.logArgsLenLimit)
	}
	return append(attrs, slog.Any("args", values))
}

func formatLogArg(arg any, limit int) any {
	switch v := arg.(type) {
	case []byte:
		if len(v) > limit {
			return fmt.Sprintf("%x (truncated %d bytes)", v[:limit], len(v)-limit)
		}
		return hex.EncodeToString(v)
	case string:
		if len(v) > limit {
			for i := range v {
				if i >= limit {
					return fmt.Sprintf("%s (truncated %d bytes)", v[:i], len(v)-i)
				}
			}
		}
	}
	return arg
}
