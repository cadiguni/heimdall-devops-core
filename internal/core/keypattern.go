package core

import (
	"fmt"
	"regexp"
	"strings"
)

// DefaultKeyPattern é a convenção de nomes dos states: um container por time,
// uma pasta por ambiente, um arquivo por aplicação.
const DefaultKeyPattern = "{env}/{app}.tfstate"

var placeholderRe = regexp.MustCompile(`\{[^{}]*\}`)

// BuildKey monta a chave do state a partir do padrão do perfil.
//
// É estrito de propósito: um marcador desconhecido, um nome com barra ou um
// ambiente faltando apontariam o comando para outro state sem que quem lê o
// cabeçalho percebesse a tempo. Recusar custa uma linha de erro.
func BuildKey(pattern, app, env string) (string, error) {
	if pattern == "" {
		pattern = DefaultKeyPattern
	}

	for _, m := range placeholderRe.FindAllString(pattern, -1) {
		if m != "{app}" && m != "{env}" {
			return "", fmt.Errorf("key_pattern %q tem marcador desconhecido %s: só {app} e {env} são aceitos", pattern, m)
		}
	}
	if !strings.Contains(pattern, "{app}") {
		return "", fmt.Errorf("key_pattern %q não tem {app}: todas as aplicações cairiam no mesmo state", pattern)
	}

	if err := checkKeyPart("--app", app); err != nil {
		return "", err
	}
	if strings.Contains(pattern, "{env}") {
		if env == "" {
			return "", fmt.Errorf("faltou --env: o key_pattern %q separa os states por ambiente", pattern)
		}
		if err := checkKeyPart("--env", env); err != nil {
			return "", err
		}
	} else if env != "" {
		return "", fmt.Errorf("--env %q informado, mas o key_pattern %q não tem {env}", env, pattern)
	}

	key := strings.ReplaceAll(pattern, "{app}", app)
	key = strings.ReplaceAll(key, "{env}", env)
	return key, nil
}

// checkKeyPart recusa o que mudaria a pasta do state em vez do nome.
func checkKeyPart(flag, v string) error {
	switch {
	case v == "":
		return fmt.Errorf("faltou %s", flag)
	case strings.ContainsAny(v, "/\\"):
		return fmt.Errorf("%s %q tem barra: é um nome, não um caminho", flag, v)
	case strings.Contains(v, ".."):
		return fmt.Errorf("%s %q tem '..'", flag, v)
	case strings.ContainsAny(v, "{} \t"):
		return fmt.Errorf("%s %q tem caractere inválido para nome de state", flag, v)
	}
	return nil
}
