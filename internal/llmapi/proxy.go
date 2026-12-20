package llmapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"

	"app/internal/freellmdb"
)

// Egress proxy (§64). Precedencia: modelo > key > global. Sin
// configuración no se toca el transporte histórico. Las URLs con
// credenciales viven cifradas (columnas proxy_* del original y,
// para el global, un JSON cifrado en settings); nunca se muestran
// ni se registran en claro: la UI solo ve MaskProxyURL y los
// errores de red se sanean con SanitizeProxyError.

const (
	// GlobalProxySetting guarda el proxy global cifrado como JSON
	// {encrypted, iv, authTag}; nunca la URL en claro.
	GlobalProxySetting = "gollm_proxy_global"
	// LegacyProxySetting es el setting del original (proxy_url en
	// claro). Se honra si una BD importada lo trae, pero Ajustes
	// escribe siempre el cifrado y borra este al guardar.
	LegacyProxySetting = "proxy_url"
)

var proxySchemes = map[string]bool{
	"http": true, "https": true,
	"socks4": true, "socks4a": true, "socks5": true, "socks5h": true,
}

// ValidateProxyURL acepta vacío (sin proxy) o una URL de proxy con
// esquema soportado y host. El error nunca incluye la URL.
func ValidateProxyURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if len(raw) > 2048 {
		return errors.New("la URL del proxy es demasiado larga")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || !proxySchemes[strings.ToLower(u.Scheme)] {
		return errors.New("URL de proxy no válida: usa http, https, socks4, socks4a, socks5 o socks5h, por ejemplo socks5://usuario:clave@host:1080")
	}
	if u.Path != "" && u.Path != "/" {
		return errors.New("la URL del proxy no debe llevar ruta")
	}
	return nil
}

// MaskProxyURL deja esquema y host, nunca credenciales.
func MaskProxyURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(proxy configurado)"
	}
	return strings.ToLower(u.Scheme) + "://" + u.Host
}

// EncryptProxyURL cifra para las columnas proxy_*; vacío devuelve
// tres nil para guardar NULL.
func EncryptProxyURL(raw string) (encrypted, iv, authTag any, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil, nil, nil
	}
	if err := ValidateProxyURL(raw); err != nil {
		return nil, nil, nil, err
	}
	e, i, t, err := freellmdb.EncryptSecret(raw)
	return e, i, t, err
}

// DecryptProxyColumns descifra un triple proxy_*; vacío = sin proxy.
func DecryptProxyColumns(encrypted, iv, authTag string) (string, error) {
	if strings.TrimSpace(encrypted) == "" {
		return "", nil
	}
	return freellmdb.DecryptSecret(encrypted, iv, authTag)
}

// EncodeGlobalProxy serializa el proxy global cifrado para settings.
func EncodeGlobalProxy(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if err := ValidateProxyURL(raw); err != nil {
		return "", err
	}
	e, i, t, err := freellmdb.EncryptSecret(raw)
	if err != nil {
		return "", err
	}
	enc, err := json.Marshal(map[string]string{
		"encrypted": e, "iv": i, "authTag": t,
	})
	return string(enc), err
}

// DecodeGlobalProxy lee el JSON cifrado del proxy global.
func DecodeGlobalProxy(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	var cols struct {
		Encrypted string `json:"encrypted"`
		IV        string `json:"iv"`
		AuthTag   string `json:"authTag"`
	}
	if json.Unmarshal([]byte(raw), &cols) != nil || cols.Encrypted == "" {
		return "", errors.New("proxy global guardado no válido")
	}
	return freellmdb.DecryptSecret(cols.Encrypted, cols.IV, cols.AuthTag)
}

// SanitizeProxyError quita cualquier URL de proxy con credenciales
// de un error de red antes de registrarlo o devolverlo. Los errores
// de Go suelen citar la URL destino, no la del proxy, pero un dial
// SOCKS/HTTP puede citar host y usuario: se corta por si acaso.
func SanitizeProxyError(msg string, proxyURLs ...string) string {
	for _, raw := range proxyURLs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		msg = strings.ReplaceAll(msg, raw, MaskProxyURL(raw))
		if u, err := url.Parse(raw); err == nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				msg = strings.ReplaceAll(msg, pass, "***")
			}
			if user := u.User.Username(); user != "" {
				msg = strings.ReplaceAll(msg, user+"@", "***@")
			}
		}
	}
	return msg
}

type egressSelection struct {
	proxyURL   string
	direct     bool
	configured bool
	invalid    bool
}

type egressContextKey struct{}

func withEgressSelection(ctx context.Context, sel egressSelection) context.Context {
	return context.WithValue(ctx, egressContextKey{}, sel)
}

func egressFromContext(ctx context.Context) (egressSelection, bool) {
	if ctx == nil {
		return egressSelection{}, false
	}
	sel, ok := ctx.Value(egressContextKey{}).(egressSelection)
	return sel, ok
}

// ModelEgressRow es la fila model_egress del original.
type ModelEgressRow struct {
	Mode      string
	Encrypted string
	IV        string
	AuthTag   string
	Found     bool
}

type modelEgressStore interface {
	ModelEgress(ctx context.Context, modelDBID int64) (ModelEgressRow, error)
}

func (s *Service) decryptProxy(encrypted, iv, authTag string) (string, error) {
	if strings.TrimSpace(encrypted) == "" {
		return "", nil
	}
	if s.Decrypt != nil {
		return s.Decrypt(encrypted, iv, authTag)
	}
	return freellmdb.DecryptSecret(encrypted, iv, authTag)
}

func (s *Service) globalProxy(ctx context.Context) egressSelection {
	if raw := s.setting(ctx, GlobalProxySetting); raw != "" {
		plain, err := DecodeGlobalProxy(raw)
		if err != nil || ValidateProxyURL(plain) != nil || plain == "" {
			return egressSelection{configured: true, invalid: true}
		}
		return egressSelection{proxyURL: plain, configured: true}
	}
	if raw := strings.TrimSpace(s.setting(ctx, LegacyProxySetting)); raw != "" {
		if ValidateProxyURL(raw) != nil {
			return egressSelection{configured: true, invalid: true}
		}
		return egressSelection{proxyURL: raw, configured: true}
	}
	for _, name := range []string{"PROXY_URL", "ALL_PROXY", "all_proxy", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if raw := strings.TrimSpace(os.Getenv(name)); raw != "" {
			if ValidateProxyURL(raw) != nil {
				return egressSelection{configured: true, invalid: true}
			}
			return egressSelection{proxyURL: raw, configured: true}
		}
	}
	return egressSelection{}
}

// resolveEgress aplica modelo > key > global. Un proxy configurado
// pero indescifrable/inválido NO cae a directo: marca invalid y el
// cliente resultante falla con error saneado.
func (s *Service) resolveEgress(ctx context.Context, model *Model, key *Key) egressSelection {
	if model != nil && model.DBID != 0 {
		if store, ok := s.Store.(modelEgressStore); ok {
			if row, err := store.ModelEgress(ctx, model.DBID); err == nil && row.Found {
				switch row.Mode {
				case "direct":
					return egressSelection{direct: true, configured: true}
				case "proxy":
					plain, err := s.decryptProxy(row.Encrypted, row.IV, row.AuthTag)
					if err != nil {
						return egressSelection{configured: true, invalid: true}
					}
					if strings.TrimSpace(plain) == "" {
						// proxy sin URL propia = proxy global
						// (semántica del original).
						if global := s.globalProxy(ctx); global.configured {
							return global
						}
						return egressSelection{configured: true, invalid: true}
					}
					if ValidateProxyURL(plain) != nil {
						return egressSelection{configured: true, invalid: true}
					}
					return egressSelection{proxyURL: plain, configured: true}
				}
			}
		}
	}
	if key != nil && strings.TrimSpace(key.ProxyEncrypted) != "" {
		plain, err := s.decryptProxy(key.ProxyEncrypted, key.ProxyIV, key.ProxyAuthTag)
		if err != nil || ValidateProxyURL(plain) != nil || strings.TrimSpace(plain) == "" {
			return egressSelection{configured: true, invalid: true}
		}
		return egressSelection{proxyURL: plain, configured: true}
	}
	return s.globalProxy(ctx)
}

// withEgressFor fija la selección en el contexto para que todo el
// intento (chat, nativo, CommandCode) salga por la misma ruta.
func (s *Service) withEgressFor(ctx context.Context, model *Model, key *Key) context.Context {
	return withEgressSelection(ctx, s.resolveEgress(ctx, model, key))
}

type egressErrorTransport struct{}

func (egressErrorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("proxy de salida configurado pero no utilizable (revisa Ajustes > Proxy de salida)")
}

var proxyTransportCache sync.Map // hash -> *http.Transport

func proxyTransport(raw string) (*http.Transport, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(raw))
	cacheKey := hex.EncodeToString(sum[:])
	if cached, ok := proxyTransportCache.Load(cacheKey); ok {
		return cached.(*http.Transport), nil
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("transporte por defecto no clonable")
	}
	transport := base.Clone()
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https":
		transport.Proxy = http.ProxyURL(u)
	case "socks5", "socks5h":
		// x/net/proxy resuelve el destino en el proxy para
		// socks5 (DNS remoto), que es la semántica socks5h.
		dialer, err := proxy.FromURL(u, &net.Dialer{Timeout: 30 * time.Second})
		if err != nil {
			return nil, err
		}
		transport.Proxy = nil
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if cd, ok := dialer.(proxy.ContextDialer); ok {
				return cd.DialContext(ctx, network, addr)
			}
			return dialer.Dial(network, addr)
		}
	case "socks4", "socks4a":
		transport.Proxy = nil
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialSOCKS4(ctx, u, addr, scheme == "socks4a")
		}
	default:
		return nil, fmt.Errorf("esquema de proxy no soportado")
	}
	actual, _ := proxyTransportCache.LoadOrStore(cacheKey, transport)
	return actual.(*http.Transport), nil
}

// dialSOCKS4 implementa SOCKS4/4a mínimo (CONNECT TCP, sin auth
// salvo userid de la URL).
func dialSOCKS4(ctx context.Context, u *url.URL, addr string, remoteDNS bool) (net.Conn, error) {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := net.LookupPort("tcp", portText)
	if err != nil {
		return nil, err
	}
	proxyAddr := u.Host
	if u.Port() == "" {
		proxyAddr = net.JoinHostPort(u.Hostname(), "1080")
	}
	dialer := net.Dialer{Timeout: 30 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (net.Conn, error) {
		conn.Close()
		return nil, err
	}
	var ip net.IP
	domain := ""
	if remoteDNS {
		ip = net.IPv4(0, 0, 0, 1)
		domain = host
	} else {
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
		if err != nil || len(ips) == 0 {
			return fail(errors.New("SOCKS4 no resuelve el destino a IPv4; usa socks4a o socks5"))
		}
		ip = ips[0].To4()
		if ip == nil {
			return fail(errors.New("SOCKS4 solo admite destinos IPv4; usa socks4a o socks5"))
		}
	}
	userID := ""
	if u.User != nil {
		userID = u.User.Username()
	}
	req := []byte{4, 1, byte(port >> 8), byte(port), ip[0], ip[1], ip[2], ip[3]}
	req = append(req, userID...)
	req = append(req, 0)
	if domain != "" {
		req = append(req, domain...)
		req = append(req, 0)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := conn.Write(req); err != nil {
		return fail(err)
	}
	resp := make([]byte, 8)
	read := 0
	for read < len(resp) {
		n, err := conn.Read(resp[read:])
		if err != nil {
			return fail(err)
		}
		read += n
	}
	_ = conn.SetDeadline(time.Time{})
	if resp[1] != 0x5a {
		return fail(fmt.Errorf("el proxy SOCKS4 rechazó la conexión (código %d)", resp[1]))
	}
	return conn, nil
}

// clientCtx devuelve el cliente HTTP según la selección del
// contexto o, sin selección, el proxy global. Sin proxy devuelve
// exactamente el cliente histórico (inyectado o DefaultClient).
func (s *Service) clientCtx(ctx context.Context) *http.Client {
	sel, ok := egressFromContext(ctx)
	if !ok {
		sel = s.globalProxy(ctx)
	}
	if !sel.configured {
		return s.client()
	}
	if sel.invalid {
		return &http.Client{Transport: egressErrorTransport{}}
	}
	base := s.client()
	if sel.direct {
		transport, ok := base.Transport.(*http.Transport)
		if base.Transport == nil {
			if def, ok := http.DefaultTransport.(*http.Transport); ok {
				transport, ok = def, true
			}
		}
		if !ok || transport == nil {
			// Transporte inyectado (tests): no se puede forzar
			// directo sin romper el mock; en producción el
			// transporte es el estándar y sí se fuerza.
			return base
		}
		clone := transport.Clone()
		clone.Proxy = nil
		out := *base
		out.Transport = clone
		return &out
	}
	transport, err := proxyTransport(sel.proxyURL)
	if err != nil {
		return &http.Client{Transport: egressErrorTransport{}}
	}
	out := *base
	out.Transport = transport
	return &out
}

// EgressConfigured informa para doctor/panel sin revelar la URL.
func (s *Service) EgressConfigured(ctx context.Context) (global bool, masked string) {
	sel := s.globalProxy(ctx)
	if !sel.configured {
		return false, ""
	}
	if sel.invalid {
		return true, "(no utilizable)"
	}
	return true, MaskProxyURL(sel.proxyURL)
}
