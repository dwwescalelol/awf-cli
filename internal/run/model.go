package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/firebase/genkit/go/ai"
	"github.com/firebase/genkit/go/genkit"
	"github.com/firebase/genkit/go/plugins/anthropic"
	"github.com/firebase/genkit/go/plugins/compat_oai/openai"
	"github.com/firebase/genkit/go/plugins/googlegenai"
	"github.com/firebase/genkit/go/plugins/ollama"
)

var (
	ErrNoProvider    = errors.New("no backend for the provider")
	ErrNoCredentials = errors.New("no credentials for the provider")
	ErrNoModel       = errors.New("no model, set model on the workflow or the task")
)

// Model generates one model response to a conversation.
type Model interface {
	Generate(ctx context.Context, req *ai.ModelRequest) (*ai.ModelResponse, error)
}

// Models resolves an OpenAWF model, written provider/name, to a Model the
// runner can call.
type Models interface {
	Resolve(model string) (Model, error)
}

// provider is a Genkit plugin that serves one OpenAWF provider.
type provider struct {
	// plugin is the Genkit plugin's name, the prefix of its model names.
	plugin string
	// env lists environment variables, any one of which authenticates the
	// plugin. An empty list needs none.
	env []string
	new func() genkit.GenkitOption
}

var providers = map[string]provider{
	"anthropic": {plugin: "anthropic", env: []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}, new: func() genkit.GenkitOption {
		return genkit.WithPlugins(&anthropic.Anthropic{})
	}},
	"google": {plugin: "googleai", env: []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}, new: func() genkit.GenkitOption {
		return genkit.WithPlugins(&googlegenai.GoogleAI{})
	}},
	"openai": {plugin: "openai", env: []string{"OPENAI_API_KEY"}, new: func() genkit.GenkitOption {
		return genkit.WithPlugins(&openai.OpenAI{})
	}},
	"ollama": {plugin: "ollama", new: func() genkit.GenkitOption {
		host := os.Getenv("OLLAMA_HOST")
		if host == "" {
			host = "http://localhost:11434"
		}
		return genkit.WithPlugins(&ollama.Ollama{ServerAddress: host})
	}},
}

// Genkit resolves models through Genkit plugins. A plugin is initialised
// only when its credentials are present.
type Genkit struct {
	g       *genkit.Genkit
	enabled map[string]bool
}

func NewGenkit(ctx context.Context) *Genkit {
	var opts []genkit.GenkitOption
	enabled := map[string]bool{}
	for name, p := range providers {
		if authenticated(p) {
			opts = append(opts, p.new())
			enabled[name] = true
		}
	}
	return &Genkit{g: genkit.Init(ctx, opts...), enabled: enabled}
}

func authenticated(p provider) bool {
	if len(p.env) == 0 {
		return true
	}
	for _, name := range p.env {
		if os.Getenv(name) != "" {
			return true
		}
	}
	return false
}

func (k *Genkit) Resolve(model string) (Model, error) {
	name, p, err := split(model)
	if err != nil {
		return nil, err
	}
	if !k.enabled[name] {
		return nil, fmt.Errorf("%s: %w, set %s", model, ErrNoCredentials, strings.Join(providers[name].env, " or "))
	}
	m := genkit.LookupModel(k.g, p.plugin+"/"+strings.SplitN(model, "/", 2)[1])
	if m == nil {
		return nil, fmt.Errorf("%s: %w", model, ErrNoProvider)
	}
	return genkitModel{m}, nil
}

func split(model string) (string, provider, error) {
	name, _, ok := strings.Cut(model, "/")
	p, known := providers[name]
	if !ok || !known {
		return "", provider{}, fmt.Errorf("%s: %w %q", model, ErrNoProvider, name)
	}
	return name, p, nil
}

type genkitModel struct{ m ai.Model }

func (g genkitModel) Generate(ctx context.Context, req *ai.ModelRequest) (*ai.ModelResponse, error) {
	return g.m.Generate(ctx, req, nil)
}

// resolveChain returns the first model of chain that models can run, per
// runner section 3.1.
func resolveChain(models Models, chain []string) (string, Model, error) {
	if len(chain) == 0 {
		return "", nil, ErrNoModel
	}
	var errs []error
	for _, name := range chain {
		m, err := models.Resolve(name)
		if err == nil {
			return name, m, nil
		}
		errs = append(errs, err)
	}
	return "", nil, errors.Join(errs...)
}
