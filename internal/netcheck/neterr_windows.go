package netcheck

import (
	"errors"
	"syscall"
)

// Códigos do Winsock. No Windows os syscall.ECONN* do Go são valores
// inventados que nunca chegam de uma conexão real, então errors.Is contra eles
// não casa: o erro vem com o número do WSA. Visto no CI em Windows, onde um
// servidor que fecha sem ler tudo virou "wsarecv: An established connection
// was aborted" em vez de fim de conexão.
const (
	wsaeNetUnreach  = syscall.Errno(10051) // WSAENETUNREACH
	wsaeConnAborted = syscall.Errno(10053) // WSAECONNABORTED
	wsaeConnReset   = syscall.Errno(10054) // WSAECONNRESET
	wsaeConnRefused = syscall.Errno(10061) // WSAECONNREFUSED
	wsaeHostUnreach = syscall.Errno(10065) // WSAEHOSTUNREACH
)

func platformErrno(err error, codes ...syscall.Errno) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	for _, c := range codes {
		if errno == c {
			return true
		}
	}
	return false
}

func isPlatformRefused(err error) bool { return platformErrno(err, wsaeConnRefused) }

func isPlatformUnreachable(err error) bool {
	return platformErrno(err, wsaeNetUnreach, wsaeHostUnreach)
}

func isPlatformClosed(err error) bool {
	return platformErrno(err, wsaeConnAborted, wsaeConnReset)
}
