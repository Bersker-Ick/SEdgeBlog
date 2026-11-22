package httpapi

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/rendering"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/themes"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/uploads"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/writing"
	"net/http"
	"path/filepath"
)

func toObject(v any) (cryptox.OrderedObject, error) {
	if o, ok := v.(cryptox.OrderedObject); ok {
		return o, nil
	}
	b, e := json.Marshal(v)
	if e != nil {
		return nil, e
	}
	raw, e := contracts.DecodeJSON(b)
	if e != nil {
		return nil, e
	}
	o, _ := raw.(cryptox.OrderedObject)
	return o, nil
}
func (a *App) moduleRoute(pattern string, admin bool, h func(*http.Request) (any, int, error)) {
	a.route(pattern, admin, func(r *http.Request) (response, error) {
		v, status, e := h(r)
		return response{Data: v, Status: status}, e
	})
}
func (a *App) registerServices() error {
	dataDir := a.options.DataDir
	if dataDir == "" {
		dataDir = filepath.Dir(a.DB.Path)
	}
	themeRoot := a.options.ThemeRoot
	if themeRoot == "" {
		themeRoot = filepath.Join(dataDir, "themes")
	}
	a.Rendering = &rendering.Service{DB: a.DB, Executors: a.options.Executors, Root: filepath.Join(dataDir, "render-cache")}
	storageOptions := a.options.Storage
	if storageOptions.Keyring == nil {
		storageOptions.Keyring = a.options.Security.Keyring
	}
	if storageOptions.AssetRoot == "" {
		storageOptions.AssetRoot = filepath.Join(dataDir, "assets")
	}
	a.Storage = storage.New(a.DB, a.Security, storageOptions)
	if !a.options.SkipInitialization {
		if e := a.Storage.Initialize(context.Background()); e != nil {
			return e
		}
		if e := a.Extensions.Ensure(context.Background()); e != nil {
			return e
		}
	}
	assetOptions := a.options.Assets
	assetOptions.Executors = a.options.Executors
	assetOptions.BodyMediaReferences = a.Rendering.References
	if assetOptions.Root == "" {
		assetOptions.Root = storageOptions.AssetRoot
	}
	if assetOptions.Available == nil {
		assetOptions.Available = func(kind string) bool {
			if a.options.Executors == nil {
				return false
			}
			_, ok := a.options.Executors.Bindings[kind]
			return ok
		}
	}
	a.Uploads = &uploads.Service{DB: a.DB, Executors: a.options.Executors, Root: filepath.Join(dataDir, "upload-inputs"), Keyring: storageOptions.Keyring, Policies: a.options.UploadPolicies}
	if a.options.Executors != nil {
		a.options.Executors.ResolveUploadSecrets = a.Uploads.ResolveSecrets
	}
	if assetOptions.DeliverObject == nil {
		assetOptions.DeliverObject = a.Uploads.AssetDelivery(a.Storage)
	}
	a.Assets = assets.New(a.DB, a.Security, a.Storage, assetOptions)
	a.Storage.RegisterRoutes(a.moduleRoute)
	a.Assets.RegisterRoutes(a.moduleRoute)
	a.Assets.RegisterStreams(a.mux, writeError)
	a.Themes = &themes.Service{DB: a.DB, Security: a.Security, Root: themeRoot, BuiltinRoot: a.options.BuiltinThemeRoot, RuntimeDigest: a.options.ThemeRuntimeDigest, DataDir: dataDir, PreviewPattern: a.options.PreviewOrigin, AdminOrigin: storageOptions.AdminOrigin, Parse: contracts.ParseObject, Executors: a.options.Executors}
	a.Build = &build.Service{DB: a.DB, Executors: a.options.Executors, AssetRoot: assetOptions.Root, ThemeArchive: func(ctx context.Context, digest string) (string, error) { return a.Themes.ArchivePath(digest) }}
	a.Themes.Build = a.Build.Build
	a.Themes.EnsureExtensions = a.Extensions.Ensure
	a.Themes.ExtensionsFingerprint = func(ctx context.Context) (string, error) {
		v, e := a.Extensions.Fingerprint(ctx)
		if e != nil {
			return "", e
		}
		o, e := toObject(v)
		if e != nil {
			return "", e
		}
		return cryptox.LegacyJSONHash(o)
	}
	a.Publishing = &publishing.Service{DB: a.DB, Security: a.Security, Content: a.Content, PublishingTheme: a.Themes.Publishing, FreezeMedia: a.Assets.FreezeBundleMedia, AssertCompatibility: a.Themes.AssertPublishingCompatibility, ValidatePaths: func(bundle cryptox.OrderedObject) error {
		return contracts.ValidatePublicPaths(contracts.Plain(bundle).(map[string]any))
	}, FreezeExtensions: func(ctx context.Context) (cryptox.OrderedObject, error) {
		v, e := a.Extensions.Freeze(ctx)
		if e != nil {
			return nil, e
		}
		return contracts.ParseObject("PublishedExtensionsSchema", v)
	}, PublicAnalytics: func(ctx context.Context) (cryptox.OrderedObject, error) {
		v, e := a.Analytics.Public(ctx)
		if e != nil {
			return nil, e
		}
		return toObject(v)
	}}
	a.Publishing.Prepare = func(ctx context.Context, selections []publishing.Selection) (context.Context, error) {
		if e := a.Themes.Ensure(ctx); e != nil {
			return ctx, e
		}
		contents, e := a.Publishing.Selected(ctx, selections)
		if e != nil {
			return ctx, e
		}
		for _, c := range contents {
			if _, e = a.Rendering.ReferencesForAction(ctx, content.Text(c, "format"), content.Text(c, "body")); e != nil {
				return ctx, e
			}
		}
		return ctx, nil
	}
	a.Themes.MakeBundle = func(ctx context.Context, values []themes.Object, theme, identity, extensions themes.Object) (themes.Object, error) {
		selections := []publishing.Selection{}
		for _, v := range values {
			selections = append(selections, publishing.Selection{ID: content.Text(v, "id"), Revision: content.Number(content.Value(v, "revision"))})
		}
		ctx, e := a.Publishing.Prepare(ctx, selections)
		if e != nil {
			return nil, e
		}
		return a.Publishing.MakeBundle(ctx, selections, theme, identity, extensions, false)
	}
	a.Themes.ReleaseIdentity = a.Publishing.Identity
	a.Themes.PersistRelease = func(ctx context.Context, b cryptox.OrderedObject, targets []string) (cryptox.OrderedObject, error) {
		return a.Publishing.Persist(ctx, b, targets, true)
	}
	a.Writing.PreparePublish = a.Publishing.Prepare
	a.Writing.QueueRelease = func(ctx context.Context, p *security.Principal, selections []writing.Selection, targets []string, reason string) (any, error) {
		return a.Publishing.QueueAuthorizedRelease(ctx, p, selections, targets, reason)
	}
	a.Publishing.RegisterReviewRoutes(a.moduleRoute)
	a.registerPublication()
	a.registerComments()
	a.registerCapacity()
	a.registerReleaseWorker(dataDir)
	a.registerSearchPush(dataDir)
	a.registerThemes()
	a.registerOperations(dataDir, themeRoot, assetOptions)
	adminDir := a.options.AdminDir
	if adminDir == "" {
		adminDir = filepath.Join("apps", "admin", "dist")
	}
	return a.registerAdminStatic(adminDir)
}
