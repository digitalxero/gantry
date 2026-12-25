// Command fixture runs only inside the disposable kind acceptance test.
// With no arguments it serves the application. In gateway mode it exposes
// the sample Git repository and proxies HTTPS to a test hub Service.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"sync/atomic"
	"time"

	"gantry/internal/testpki"
)

func main() {
	if len(os.Args) == 4 && os.Args[1] == "pki" {
		err := testpki.Issue(os.Args[2], os.Args[3], []string{"dev-0", "dev-1", "replacement"}, func(name string, leaf *x509.Certificate) {
			if name == "replacement" {
				leaf.URIs[0].Path = "/gantry/controller/dev-1"
			}
		})
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "meter" {
		meter()
		return
	}
	if (len(os.Args) == 3 || len(os.Args) == 4) && os.Args[1] == "load" {
		meterControl(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "traffic" {
		drive(os.Args[2:])
		return
	}
	mux := http.NewServeMux()
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: time.Minute}
	if len(os.Args) == 3 && os.Args[1] == "gateway" {
		upstream, err := url.Parse(os.Args[2])
		if err != nil || upstream.Scheme != "http" || upstream.Hostname() == "" {
			log.Fatal("missing test upstream")
		}
		if os.Getenv("ROLLOUT_TEST") == "1" {
			metrics := *upstream
			metrics.Host = net.JoinHostPort(upstream.Hostname(), "30990")
			mux.Handle("/api/v1/query", httputil.NewSingleHostReverseProxy(&metrics))
			peer := net.ParseIP(os.Getenv("SECOND_NODE"))
			if peer == nil {
				log.Fatal("missing second test node")
			}
			remote := *upstream
			remote.Host = net.JoinHostPort(peer.String(), "30991")
			mux.Handle("/dev-1/api/v1/query", http.StripPrefix("/dev-1", httputil.NewSingleHostReverseProxy(&remote)))
		}
		mux.Handle("/repository/", http.StripPrefix("/repository/", http.FileServer(http.Dir("/git"))))
		mux.Handle("/internal/", http.NotFoundHandler())
		mux.Handle("/api/v1/controller/", http.NotFoundHandler())
		mux.Handle("/", httputil.NewSingleHostReverseProxy(upstream))
		srv.Addr = ":8443"
		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{certificate()}, MinVersion: tls.VersionTLS13}
		log.Fatal(srv.ListenAndServeTLS("", ""))
	}
	if os.Getenv("SERVER_PORT") != "8080" || os.Getenv("DELIVERY_MODE") == "" {
		log.Fatal("missing delivery environment or port")
	}
	if id := os.Getenv("GANTRY_RELEASE"); id != "" {
		instrument(mux, id, os.Getenv("DELIVERY_MODE"))
	}
	srv.Addr = ":" + os.Getenv("SERVER_PORT")
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintln(w, "ready", os.Getenv("DELIVERY_MODE"))
	})
	log.Fatal(srv.ListenAndServe())
}

// The ephemeral public certificate is the only data the gateway outputs.
// Its private key never leaves this process.
func certificate() tls.Certificate {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	cert := &x509.Certificate{
		Subject:      pkix.Name{CommonName: "Gantry disposable test gateway"},
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(2 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		log.Fatal(err)
	}
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok {
			cert.IPAddresses = append(cert.IPAddresses, network.IP)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		log.Fatal(err)
	}
	if err = pem.Encode(os.Stdout, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		log.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// Drive both public and opt-in Services. Each request opens a connection
// so a previous keep-alive cannot hide a traffic switch in this test.
func drive(names []string) {
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	for _, name := range names {
		for _, cohort := range []bool{false, true} {
			go func() {
				suffix := ""
				if cohort {
					suffix = "-preview"
				}
				// Resolve the Service VIP once instead of forcing DNS traffic
				// on every request from 100 independent cohorts. The selector
				// still chooses the backing pod on every fresh TCP connection.
				host := name + suffix
				var endpoint string
				for {
					if endpoint == "" {
						addrs, err := net.LookupHost(host)
						if err != nil || len(addrs) == 0 {
							time.Sleep(500 * time.Millisecond)
							continue
						}
						endpoint = "http://" + net.JoinHostPort(addrs[0], "80") + "/orders"
					}
					req, err := http.NewRequest(http.MethodGet, endpoint, nil)
					if err != nil {
						log.Fatal(err)
					}
					req.Host = host
					if cohort {
						req.Header.Set("X-Cohort", "preview")
					}
					if resp, err := client.Do(req); err == nil {
						_, _ = io.Copy(io.Discard, resp.Body)
						_ = resp.Body.Close()
					} else {
						endpoint = ""
					}
					time.Sleep(100 * time.Millisecond)
				}
			}()
		}
	}
	select {}
}

func instrument(mux *http.ServeMux, release, mode string) {
	var ok, fail atomic.Uint64
	mux.HandleFunc("GET /orders", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gantry-Release", release)
		if mode == "broken" || mode == "live-errors" && r.Header.Get("X-Cohort") != "preview" {
			fail.Add(1)
			http.Error(w, "failure", http.StatusInternalServerError)
			return
		}
		ok.Add(1)
		_, _ = io.WriteString(w, release)
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		w.Header().Set("Connection", "close")
		if mode == "blind" {
			return
		}
		_, _ = fmt.Fprintf(w, "# TYPE http_requests_total counter\nhttp_requests_total{code=\"200\",release=%q} %d\nhttp_requests_total{code=\"500\",release=%q} %d\n", release, ok.Load(), release, fail.Load())
	})
}
