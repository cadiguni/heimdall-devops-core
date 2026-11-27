package netcheck

import (
	"net"
	"os"
	"strings"
	"testing"
)

// Os erros chegam embrulhados como o Go os entrega numa conexão real.
func TestDescribeErrCodigosDoWinsock(t *testing.T) {
	wrap := func(code error) error {
		return &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("wsarecv", code)}
	}
	cases := []struct {
		err  error
		want string
	}{
		{wrap(wsaeConnAborted), "fechou a conexão sem responder"},
		{wrap(wsaeConnReset), "fechou a conexão sem responder"},
		{wrap(wsaeConnRefused), "conexão recusada"},
		{wrap(wsaeHostUnreach), "rede inalcançável"},
	}
	for _, c := range cases {
		if got := describeErr(c.err, 0); !strings.Contains(got, c.want) {
			t.Errorf("describeErr(%v) = %q, quero %q", c.err, got, c.want)
		}
	}
}
