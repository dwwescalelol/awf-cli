package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/firebase/genkit/go/ai"
	"github.com/firebase/genkit/go/genkit"
	"github.com/firebase/genkit/go/plugins/anthropic"
	"github.com/firebase/genkit/go/plugins/compat_oai/openai"
	"github.com/firebase/genkit/go/plugins/googlegenai"
	"github.com/firebase/genkit/go/plugins/ollama"
	oai "github.com/openai/openai-go"
	"github.com/openai/openai-go/shared"
	"google.golang.org/genai"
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

// Models resolves an OpenAWF model, written provider/name, and an effort to
// a Model the runner can call.
type Models interface {
	Resolve(model, effort string) (Model, error)
}

// provider is a Genkit plugin that serves one OpenAWF provider.
type provider struct {
	// plugin is the Genkit plugin's name, the prefix of its model names.
	plugin string
	// env lists environment variables, any one of which authenticates the
	// plugin. An empty list needs none.
	env []string
	new func() genkit.GenkitOption
	// config maps an effort to the plugin's nearest setting, per spec
	// section 2.5.
	config func(effort string) any
}

var providers = map[string]provider{
	"anthropic": {plugin: "anthropic", env: []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}, new: func() genkit.GenkitOption {
		return genkit.WithPlugins(&anthropic.Anthropic{})
	}, config: func(effort string) any {
		return sdk.MessageNewParams{OutputConfig: sdk.OutputConfigParam{Effort: sdk.OutputConfigEffort(effort)}}
	}},
	"google": {plugin: "googleai", env: []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}, new: func() genkit.GenkitOption {
		return genkit.WithPlugins(&googlegenai.GoogleAI{})
	}, config: func(effort string) any {
		return genai.GenerateContentConfig{ThinkingConfig: &genai.ThinkingConfig{ThinkingLevel: genai.ThinkingLevel(strings.ToUpper(effort))}}
	}},
	"openai": {plugin: "openai", env: []string{"OPENAI_API_KEY"}, new: func() genkit.GenkitOption {
		return genkit.WithPlugins(&openai.OpenAI{})
	}, config: func(effort string) any {
		return oai.ChatCompletionNewParams{ReasoningEffort: shared.ReasoningEffort(effort)}
	}},
	"ollama": {plugin: "ollama", new: func() genkit.GenkitOption {
		host := os.Getenv("OLLAMA_HOST")
		if host == "" {
			host = "http://localhost:11434"
		}
		return genkit.WithPlugins(&ollama.Ollama{ServerAddress: host})
	}, config: func(effort string) any {
		return &ollama.GenerateContentConfig{Think: ollama.ThinkEffort(effort)}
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

func (k *Genkit) Resolve(model, effort string) (Model, error) {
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
	g := genkitModel{m: m}
	if effort != "" {
		g.config = p.config(effort)
	}
	return g, nil
}

func split(model string) (string, provider, error) {
	name, _, ok := strings.Cut(model, "/")
	p, known := providers[name]
	if !ok || !known {
		return "", provider{}, fmt.Errorf("%s: %w %q", model, ErrNoProvider, name)
	}
	return name, p, nil
}

type genkitModel struct {
	m      ai.Model
	config any
}

func (g genkitModel) Generate(ctx context.Context, req *ai.ModelRequest) (*ai.ModelResponse, error) {
	req.Config = g.config
	return g.m.Generate(ctx, req, nil)
}

// resolveChain returns the first model of chain that the runner can run, per
// runner section 3.1. A model the runner's agents serve resolves to an Agent,
// and any other model to a Model.
func (x *execution) resolveChain(chain []string, effort string) (string, Model, Agent, error) {
	if len(chain) == 0 {
		return "", nil, nil, ErrNoModel
	}
	var errs []error
	for _, name := range chain {
		if x.Agents != nil {
			a, err := x.Agents.Resolve(name, effort)
			if err == nil {
				return name, nil, a, nil
			}
			if !errors.Is(err, ErrNoProvider) {
				errs = append(errs, err)
				continue
			}
		}
		m, err := x.Models.Resolve(name, effort)
		if err == nil {
			return name, m, nil, nil
		}
		errs = append(errs, err)
	}
	return "", nil, nil, errors.Join(errs...)
}
