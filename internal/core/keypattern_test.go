package core

import (
	"strings"
	"testing"
)

func TestBuildKey(t *testing.T) {
	casos := []struct {
		nome, pattern, app, env, queria string
	}{
		{"padrão", "", "webappdesenvolvimentoapi", "dev", "dev/webappdesenvolvimentoapi.tfstate"},
		{"padrão do perfil", "{env}/{app}api.tfstate", "pushweb", "hml", "hml/pushwebapi.tfstate"},
		{"sem ambiente", "{app}.tfstate", "app", "", "app.tfstate"},
		{"app repetida", "{app}/{env}/{app}.tfstate", "a", "prod", "a/prod/a.tfstate"},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			got, err := BuildKey(c.pattern, c.app, c.env)
			if err != nil {
				t.Fatalf("BuildKey: %v", err)
			}
			if got != c.queria {
				t.Errorf("chave = %q, queria %q", got, c.queria)
			}
		})
	}
}

func TestBuildKeyRecusa(t *testing.T) {
	casos := []struct {
		nome, pattern, app, env, cita string
	}{
		{"sem app", "", "", "dev", "--app"},
		{"sem env", "", "app", "", "--env"},
		{"env sobrando", "{app}.tfstate", "app", "dev", "não tem {env}"},
		{"marcador desconhecido", "{ambiente}/{app}.tfstate", "app", "dev", "{ambiente}"},
		{"padrão sem app", "{env}/fixo.tfstate", "app", "dev", "não tem {app}"},
		{"app com barra", "", "../prod/app", "dev", "barra"},
		{"env com barra", "", "app", "dev/../prod", "barra"},
		{"app com ponto ponto", "", "a..b", "dev", "'..'"},
		{"app com espaço", "", "minha app", "dev", "inválido"},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			_, err := BuildKey(c.pattern, c.app, c.env)
			if err == nil {
				t.Fatal("erro = nil, quero recusa")
			}
			if !strings.Contains(err.Error(), c.cita) {
				t.Errorf("erro não cita %q: %v", c.cita, err)
			}
		})
	}
}
