package toolctx

import "context"

// SearchRoute is supplied by the host, never by model-generated arguments.
type SearchRoute struct{ Provider, Model string }
type searchRouteKey struct{}

func WithSearchRoute(ctx context.Context, provider, model string) context.Context {
	return context.WithValue(ctx, searchRouteKey{}, SearchRoute{provider, model})
}

func CurrentSearchRoute(ctx context.Context) SearchRoute {
	route, _ := ctx.Value(searchRouteKey{}).(SearchRoute)
	return route
}
