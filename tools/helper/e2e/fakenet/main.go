// 端到端测试用的假网络：一个大文件服务器 + 几个限速不同的「节点」（HTTP CONNECT 代理）。
// 用法：fakenet -file :18080 -nodes 21001=2,21002=8/300,21003=40,21004=15
// 「/300」表示这个节点每条新连接额外延迟 300 ms（模拟远的节点）。
// 每个节点的速度单位是 Mbps，同一节点的所有连接共享这个带宽（模拟真实节点的瓶颈）。
// 目标域名以 .e2e.test 结尾时连到本机（测试「大流量网站」用）。
package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"flag"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type bucket struct {
	mu   sync.Mutex
	rate float64 // 字节/秒
	tok  float64
	last time.Time
}

func (b *bucket) take(n int) {
	for {
		b.mu.Lock()
		now := time.Now()
		b.tok += now.Sub(b.last).Seconds() * b.rate
		if b.tok > b.rate/10 {
			b.tok = b.rate / 10
		}
		b.last = now
		if b.tok >= float64(n) {
			b.tok -= float64(n)
			b.mu.Unlock()
			return
		}
		need := (float64(n) - b.tok) / b.rate
		b.mu.Unlock()
		time.Sleep(time.Duration(need * float64(time.Second)))
	}
}

func selfSigned() tls.Certificate {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "e2e.test"}, DNSNames: []string{"*.e2e.test", "*.cf.e2e.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

var blackholes = map[string][]string{}

func serveNode(addr string, mbps float64, lat time.Duration) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	b := &bucket{rate: mbps * 1e6 / 8, last: time.Now()}
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer c.Close()
			br := bufio.NewReader(c)
			req, err := http.ReadRequest(br)
			if err != nil || req.Method != "CONNECT" {
				return
			}
			time.Sleep(lat)
			target := req.Host
			_, myPort, _ := net.SplitHostPort(addr)
			for _, suf := range blackholes[myPort] {
				if h, _, _ := net.SplitHostPort(target); strings.HasSuffix(h, suf) {
					io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
					io.Copy(io.Discard, br) // 收下请求，永远不回应
					return
				}
			}
			if h, port, err := net.SplitHostPort(target); err == nil && strings.HasSuffix(h, ".e2e.test") {
				target = "127.0.0.1:" + port // 测试用域名：*.e2e.test 都指向本机
			}
			up, err := net.DialTimeout("tcp", target, 3*time.Second)
			if err != nil {
				io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
				return
			}
			defer up.Close()
			io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
			go func() { io.Copy(up, br); up.Close() }()
			buf := make([]byte, 16<<10)
			for {
				n, err := up.Read(buf)
				if n > 0 {
					b.take(n)
					if _, werr := c.Write(buf[:n]); werr != nil {
						return
					}
				}
				if err != nil {
					return
				}
			}
		}(c)
	}
}

func main() {
	file := flag.String("file", ":18080", "")
	nodes := flag.String("nodes", "", "")
	tlsAddr := flag.String("tls", "", "同样的 /big、/204，但用 https（自签证书），例如 :18443")
	black := flag.String("blackhole", "", "port=域名后缀：这个节点连这些网站时接受连接但永远不回应（模拟 Workers 连不上 Cloudflare 上的网站）")
	flag.Parse()
	zero := make([]byte, 64<<10)
	http.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(200<<20))
		for i := 0; i < (200<<20)/len(zero); i++ {
			if _, err := w.Write(zero); err != nil {
				return
			}
		}
	})
	http.HandleFunc("/204", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	for _, kv := range strings.Split(*black, ",") {
		if p, suf, ok := strings.Cut(kv, "="); ok {
			blackholes[p] = append(blackholes[p], suf)
		}
	}
	for _, kv := range strings.Split(*nodes, ",") {
		p, r, _ := strings.Cut(kv, "=")
		r, l, _ := strings.Cut(r, "/")
		f, _ := strconv.ParseFloat(r, 64)
		ms, _ := strconv.Atoi(l)
		go serveNode("127.0.0.1:"+p, f, time.Duration(ms)*time.Millisecond)
	}
	if *tlsAddr != "" {
		go func() {
			srv := &http.Server{Addr: *tlsAddr, TLSConfig: &tls.Config{Certificates: []tls.Certificate{selfSigned()}}}
			log.Fatal(srv.ListenAndServeTLS("", ""))
		}()
	}
	log.Fatal(http.ListenAndServe(*file, nil))
}
