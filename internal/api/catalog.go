package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"nixmox/internal/features/catalog"
	"nixmox/internal/features/installer"
	"nixmox/internal/features/wifi"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/wire"
)

func (s *Server) catalogRoutes(r *gin.Engine) {
	r.GET("/repos", s.repoList)
	r.POST("/repos", s.repoAdd)
	r.GET("/repos/:id", s.repoShow)
	r.DELETE("/repos/:id", s.repoRemove)
	r.POST("/repos/:id/refresh", s.repoRefresh)

	r.GET("/recipes", s.recipeList)
	r.POST("/recipes", s.recipeCreate)
	r.GET("/recipes/:id", s.recipeShow)
	r.POST("/recipes/:id/versions", s.recipeEdit)

	r.GET("/configurations", s.configurationList)
	r.POST("/configurations", s.configurationCreate)
	r.GET("/configurations/:id", s.configurationShow)
	r.POST("/configurations/:id/versions", s.configurationRevise)
	r.POST("/configurations/:id/observe", s.configurationObserve)
	r.GET("/configurations/:id/render", s.configurationRender)
	r.POST("/configurations/:id/publish", s.configurationPublish)

	r.GET("/installers", s.installerList)
	r.POST("/installers", s.installerPut)
	r.DELETE("/installers/:id", s.installerRemove)
	r.GET("/installers/methods", func(c *gin.Context) {
		p, f := installer.Methods()
		c.JSON(http.StatusOK, InstallMethods{Prepare: p, Finalize: f})
	})

	r.POST("/builds", s.buildStart)
	r.PUT("/hosts/:id/configuration", s.assign)
	r.POST("/hosts/:id/deploy", s.deploy(records.TaskDeployment))
	r.POST("/hosts/:id/install", s.deploy(records.TaskFreshDeploy))
	r.POST("/hosts/:id/rollback", s.exclusive(records.TaskRollback, func(*gin.Context) (any, bool) {
		return gin.H{"target": "previous-generation"}, true
	}))
	r.POST("/hosts/:id/launch-installer", s.exclusive(records.TaskLaunch, func(c *gin.Context) (any, bool) { return typed[records.LaunchInput](c) }))
	r.POST("/hosts/:id/media", s.exclusive(records.TaskMedia, func(c *gin.Context) (any, bool) { return typed[records.MediaInput](c) }))
	r.POST("/hosts/:id/observe", s.simple(records.TaskObserve, func(c *gin.Context) (any, bool) { return typed[records.ObserveInput](c) }))
	r.POST("/hosts/:id/installer-checks", s.simple(records.TaskInstallerCheck, func(c *gin.Context) (any, bool) { return typed[records.CheckInput](c) }))

	r.GET("/network/wifi", func(c *gin.Context) {
		l, err := wifi.List(c, s.d)
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, l)
	})
	r.POST("/network/wifi", func(c *gin.Context) {
		in, ok := body[WifiConnect](c)
		if !ok {
			return
		}
		if err := wifi.Connect(c, s.d, in.SSID, in.Password); err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"connected": in.SSID})
	})
}

type InstallMethods = wire.InstallMethods

type WifiConnect = wire.WifiConnect

func typed[T any](c *gin.Context) (any, bool) { return body[T](c) }

// ---- repositories ----

type RepoView = wire.RepoView

func (s *Server) repoList(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	repos, err := st.Repos.List(c)
	if err != nil {
		fail(c, err)
		return
	}
	status, err := st.RepoStatus.List(c)
	if err != nil {
		fail(c, err)
		return
	}
	var out []RepoView
	for _, r := range store.Values(repos) {
		v := RepoView{Repo: r}
		for _, x := range store.Values(status) {
			if x.ID == r.ID {
				v.Status = &x
			}
		}
		out = append(out, v)
	}
	page(c, out, func(r RepoView) string { return r.ID })
}

func (s *Server) repoAdd(c *gin.Context) {
	in, ok := body[records.Repo](c)
	if !ok {
		return
	}
	if _, ok := s.stores(c); !ok {
		return
	}
	r, err := s.catalog.AddRepo(c, records.Repo{Name: in.Name, URL: in.URL, Ref: in.Ref, RootDir: in.RootDir})
	reply(c, http.StatusCreated, RepoView{Repo: r}, err)
}

func (s *Server) repoShow(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	r, err := st.Repos.Get(c, c.Param("id"))
	v := RepoView{Repo: r.Value}
	if x, serr := st.RepoStatus.Get(c, c.Param("id")); serr == nil {
		v.Status = &x.Value
	}
	reply(c, http.StatusOK, v, err)
}

func (s *Server) repoRemove(c *gin.Context) {
	if _, ok := s.stores(c); ok {
		reply(c, http.StatusOK, gin.H{"removed": c.Param("id")}, s.catalog.RemoveRepo(c, c.Param("id")))
	}
}

func (s *Server) repoRefresh(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	e, err := st.Repos.Update(c, c.Param("id"), func(r *records.Repo) error { r.RefreshAt = time.Now().UTC(); return nil })
	reply(c, http.StatusAccepted, RepoView{Repo: e.Value}, err)
}

func reply(c *gin.Context, status int, v any, err error) {
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(status, v)
}

func ref(c *gin.Context) records.VersionRef {
	n, _ := strconv.Atoi(c.Query("version"))
	return records.VersionRef{ID: c.Param("id"), Version: n}
}

// ---- recipes ----

func (s *Server) recipeList(c *gin.Context) {
	if _, ok := s.stores(c); !ok {
		return
	}
	list, err := s.catalog.Recipes(c)
	if err != nil {
		fail(c, err)
		return
	}
	page(c, list, func(r records.Recipe) string { return r.ID })
}

func (s *Server) recipeShow(c *gin.Context) {
	if _, ok := s.stores(c); ok {
		r, err := s.catalog.Recipe(c, ref(c))
		reply(c, http.StatusOK, r, err)
	}
}

type RecipeEdit = wire.RecipeEdit

func (s *Server) recipeCreate(c *gin.Context) {
	if _, ok := s.stores(c); !ok {
		return
	}
	if in, ok := body[RecipeEdit](c); ok {
		r, err := s.catalog.EditRecipe(c, nil, in.Name, in.Definition)
		reply(c, http.StatusCreated, r, err)
	}
}

func (s *Server) recipeEdit(c *gin.Context) {
	if _, ok := s.stores(c); !ok {
		return
	}
	if in, ok := body[RecipeEdit](c); ok {
		base := ref(c)
		r, err := s.catalog.EditRecipe(c, &base, in.Name, in.Definition)
		reply(c, http.StatusCreated, r, err)
	}
}

// ---- configurations ----

type ConfigurationChanged = wire.ConfigurationChanged

func (s *Server) configurationList(c *gin.Context) {
	if _, ok := s.stores(c); !ok {
		return
	}
	list, err := s.catalog.Configurations(c)
	if err != nil {
		fail(c, err)
		return
	}
	for i := range list {
		list[i].Collected = nil // can be large; the single view has it
	}
	page(c, list, func(r records.Configuration) string { return r.ID })
}

func (s *Server) configurationShow(c *gin.Context) {
	if _, ok := s.stores(c); ok {
		f, err := s.catalog.Form(c, ref(c))
		reply(c, http.StatusOK, f, err)
	}
}

func (s *Server) changed(c *gin.Context, cfg records.Configuration, refresh []string, err error) {
	if err != nil {
		fail(c, err)
		return
	}
	out := ConfigurationChanged{Configuration: cfg}
	more, err := s.catalog.Incomplete(c, cfg)
	if err != nil {
		fail(c, err)
		return
	}
	if more || len(refresh) > 0 {
		t, err := s.tasks.Submit(c, s.d.S(), records.NewTask(s.d.HostID, records.TaskConfigObserve,
			records.ConfigObserveInput{Configuration: cfg.VersionRef, Names: refresh}, "configuration:"+cfg.ID))
		if err != nil {
			fail(c, err)
			return
		}
		out.Task = &t
	}
	c.JSON(http.StatusCreated, out)
}

func (s *Server) configurationCreate(c *gin.Context) {
	if _, ok := s.stores(c); !ok {
		return
	}
	if in, ok := body[catalog.NewConfiguration](c); ok {
		cfg, err := s.catalog.Create(c, in)
		s.changed(c, cfg, nil, err)
	}
}

func (s *Server) configurationRevise(c *gin.Context) {
	if _, ok := s.stores(c); !ok {
		return
	}
	in, ok := body[catalog.Change](c)
	if !ok {
		return
	}
	refresh := in.Refresh
	in.Refresh = nil // old values stay until new ones are collected
	cfg, err := s.catalog.Revise(c, c.Param("id"), in)
	s.changed(c, cfg, refresh, err)
}

func (s *Server) configurationObserve(c *gin.Context) {
	if _, ok := s.stores(c); !ok {
		return
	}
	in, ok := body[struct {
		Names []string `json:"names"`
	}](c)
	if !ok {
		return
	}
	cfg, err := s.catalog.Configuration(c, records.VersionRef{ID: c.Param("id")})
	if err == nil && cfg.Recipe == nil {
		err = bad("this configuration exists in Git and has no observations")
	}
	s.changed(c, cfg, in.Names, err)
}

func (s *Server) configurationRender(c *gin.Context) {
	if _, ok := s.stores(c); !ok {
		return
	}
	cfg, err := s.catalog.Configuration(c, ref(c))
	if err != nil {
		fail(c, err)
		return
	}
	_, out, err := s.catalog.Source(c, cfg)
	reply(c, http.StatusOK, out, err)
}

type PublishRequest = wire.PublishRequest

func (s *Server) configurationPublish(c *gin.Context) {
	if _, ok := s.stores(c); !ok {
		return
	}
	in, ok := body[PublishRequest](c)
	if !ok {
		return
	}
	if in.Mode != "commit" && in.Mode != "pull-request" {
		fail(c, bad("mode must be commit or pull-request"))
		return
	}
	cfg, err := s.catalog.Configuration(c, records.VersionRef{ID: c.Param("id"), Version: in.Version})
	if err == nil && (cfg.Recipe == nil || !cfg.CanRender) {
		err = bad("only a complete recipe configuration can be published")
	}
	if err != nil {
		fail(c, err)
		return
	}
	s.submit(c, records.NewTask(s.orSelf(in.HostID), records.TaskPublish,
		records.PublishInput{Configuration: cfg.VersionRef, TargetRepo: cfg.TargetRepo, Mode: in.Mode, Message: in.Message}, "repo:"+cfg.TargetRepo.ID))
}

func (s *Server) orSelf(host string) string {
	if host == "" {
		return s.d.HostID
	}
	return host
}

// ---- installers ----

func (s *Server) installerList(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	list, err := st.Installers.List(c)
	if err != nil {
		fail(c, err)
		return
	}
	page(c, store.Values(list), func(i records.InstallerDef) string { return i.ID })
}

func (s *Server) installerPut(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	in, ok := body[records.InstallerDef](c)
	if !ok {
		return
	}
	in.Source = nil
	err := catalog.ValidateInstaller(in)
	if err == nil {
		in.Build.TargetRepo, err = s.catalog.Pin(c, in.Build.TargetRepo.ID, in.Build.TargetRepo.SHA)
	}
	if err == nil {
		_, err = st.Installers.Put(c, in.ID, in)
	}
	reply(c, http.StatusCreated, in, err)
}

func (s *Server) installerRemove(c *gin.Context) {
	if st, ok := s.stores(c); ok {
		reply(c, http.StatusOK, gin.H{"removed": c.Param("id")}, st.Installers.Delete(c, c.Param("id")))
	}
}

// ---- host operations ----

func (s *Server) exclusive(typ string, input func(*gin.Context) (any, bool)) gin.HandlerFunc {
	return func(c *gin.Context) {
		if in, ok := input(c); ok {
			s.submit(c, records.NewTask(c.Param("id"), typ, in, records.SystemResource(c.Param("id"))))
		}
	}
}

func (s *Server) simple(typ string, input func(*gin.Context) (any, bool)) gin.HandlerFunc {
	return func(c *gin.Context) {
		if in, ok := input(c); ok {
			s.submit(c, records.NewTask(c.Param("id"), typ, in))
		}
	}
}

type BuildRequest = wire.BuildRequest

func (s *Server) buildStart(c *gin.Context) {
	if _, ok := s.stores(c); !ok {
		return
	}
	in, ok := body[BuildRequest](c)
	if !ok {
		return
	}
	out := records.BuildInput{FlakeDir: in.FlakeDir, Installables: []string{in.Installable}}
	var err error
	if in.Configuration != nil {
		var cfg records.Configuration
		if cfg, err = s.usable(c, *in.Configuration); err == nil {
			out = records.BuildInput{Configuration: &cfg.VersionRef, TargetRepo: cfg.TargetRepo, FlakeDir: cfg.FlakeDir, Installables: []string{catalog.SystemAttr(cfg, "toplevel")}}
			if in.Installable != "" {
				out.Installables[0] = in.Installable
			}
		}
	} else if in.Installable == "" {
		err = bad("configuration or installable is required")
	} else {
		out.TargetRepo, err = s.catalog.Pin(c, in.RepoID, in.SHA)
	}
	if err != nil {
		fail(c, err)
		return
	}
	s.submit(c, records.NewTask(s.orSelf(in.HostID), records.TaskBuild, out))
}

// usable resolves a configuration version that is complete enough to build.
func (s *Server) usable(c *gin.Context, v records.VersionRef) (records.Configuration, error) {
	cfg, err := s.catalog.Configuration(c, v)
	if err == nil && !cfg.CanRender {
		err = bad("configuration " + cfg.Name + " is incomplete")
	}
	return cfg, err
}

func (s *Server) assignTo(c *gin.Context, host string, v records.VersionRef) (records.Configuration, error) {
	cfg, err := s.usable(c, v)
	if err != nil {
		return cfg, err
	}
	_, err = s.d.S().Members.Update(c, host, func(m *records.Member) error {
		if m.Configuration != nil && *m.Configuration == cfg.VersionRef {
			return store.ErrSkip
		}
		m.Configuration = &cfg.VersionRef
		return nil
	})
	return cfg, err
}

func (s *Server) assign(c *gin.Context) {
	if _, ok := s.stores(c); !ok {
		return
	}
	if in, ok := body[records.VersionRef](c); ok {
		cfg, err := s.assignTo(c, c.Param("id"), in)
		cfg.Collected = nil
		reply(c, http.StatusOK, cfg, err)
	}
}

type DeployRequest = wire.DeployRequest

func (s *Server) deploy(typ string) gin.HandlerFunc {
	return func(c *gin.Context) {
		st, ok := s.stores(c)
		if !ok {
			return
		}
		in, ok := body[DeployRequest](c)
		if !ok {
			return
		}
		host := c.Param("id")
		m, err := st.Members.Get(c, host)
		if err != nil {
			fail(c, err)
			return
		}
		want := in.Configuration
		if want == nil {
			want = m.Value.Configuration
		}
		if want == nil {
			fail(c, bad("no configuration is assigned to this host"))
			return
		}
		cfg, err := s.assignTo(c, host, *want)
		if err != nil {
			fail(c, err)
			return
		}
		build := in.BuildHostID
		if build == "" {
			build = host
		} else if _, err := st.Members.Get(c, build); err != nil {
			fail(c, bad("the build host is not a member of this cluster"))
			return
		}
		s.submit(c, records.NewTask(host, typ, records.DeployInput{Configuration: cfg.VersionRef, TargetRepo: cfg.TargetRepo,
			BuildHostID: build, AutoApprove: in.AutoApprove, FinalizeID: in.FinalizeID}, records.SystemResource(host)))
	}
}
