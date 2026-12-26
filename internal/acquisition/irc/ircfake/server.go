// Package ircfake is an in-process IRC server for tests of announce ingest.
// It speaks enough of the protocol for registration, SASL PLAIN, NickServ,
// invite-only channels, PING and channel messages. No real tracker or
// network is contacted.
package ircfake

import (
	"bufio"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// Options configure the server.
type Options struct {
	TLS *tls.Config // nil serves plain TCP
	// SASL accepts PLAIN with this account and password when Account is set.
	SASLAccount, SASLPassword string
	// NickServ accepts IDENTIFY with this account and password.
	NickServAccount, NickServPassword string
	// InviteBot and InviteMessage: a PRIVMSG with this text to the bot
	// invites the client to every invite-only channel.
	InviteBot, InviteMessage string
	InviteOnly               []string
	// Taken nicks are rejected with 433.
	Taken []string
}

// Server is a running fake.
type Server struct {
	opts     Options
	listener net.Listener

	mu       sync.Mutex
	clients  map[*client]bool
	received []string
	accepts  int
	cond     *sync.Cond
}

type client struct {
	conn       net.Conn
	nick       string
	registered bool
	joined     map[string]bool
	invited    map[string]bool
	identified bool
	sasl       bool
	w          sync.Mutex
}

// Start listens on a random local port.
func Start(opts Options) (*Server, error) {
	var listener net.Listener
	var err error
	if opts.TLS != nil {
		listener, err = tls.Listen("tcp", "127.0.0.1:0", opts.TLS)
	} else {
		listener, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return nil, err
	}
	s := &Server{opts: opts, listener: listener, clients: map[*client]bool{}}
	s.cond = sync.NewCond(&s.mu)
	go s.serve()
	return s, nil
}

// Addr returns host and port.
func (s *Server) Addr() (string, int) {
	a := s.listener.Addr().(*net.TCPAddr)
	return "127.0.0.1", a.Port
}

// Close stops the server and drops clients.
func (s *Server) Close() {
	s.listener.Close()
	s.DropAll()
}

// Accepts counts accepted connections.
func (s *Server) Accepts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accepts
}

// DropAll closes every client connection.
func (s *Server) DropAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.clients {
		c.conn.Close()
	}
}

// Received returns every line clients sent.
func (s *Server) Received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.received...)
}

// WaitFor waits until a client sent a line with the prefix.
func (s *Server) WaitFor(prefix string, timeout time.Duration) bool {
	return s.wait(timeout, func() bool {
		for _, line := range s.received {
			if strings.HasPrefix(line, prefix) {
				return true
			}
		}
		return false
	})
}

// WaitJoined waits until some client joined channel.
func (s *Server) WaitJoined(channel string, timeout time.Duration) bool {
	return s.wait(timeout, func() bool {
		for c := range s.clients {
			if c.joined[strings.ToLower(channel)] {
				return true
			}
		}
		return false
	})
}

func (s *Server) wait(timeout time.Duration, ok func() bool) bool {
	deadline := time.Now().Add(timeout)
	timer := time.AfterFunc(timeout, func() {
		s.mu.Lock()
		s.cond.Broadcast()
		s.mu.Unlock()
	})
	defer timer.Stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	for !ok() {
		if time.Now().After(deadline) {
			return false
		}
		s.cond.Wait()
	}
	return true
}

// Say sends a channel message from nick to every client in the channel.
func (s *Server) Say(channel, nick, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.clients {
		if c.joined[strings.ToLower(channel)] {
			c.send(":%s!bot@fake PRIVMSG %s :%s", nick, channel, text)
		}
	}
}

// Kick removes every client from a channel.
func (s *Server) Kick(channel string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.clients {
		if c.joined[strings.ToLower(channel)] {
			delete(c.joined, strings.ToLower(channel))
			c.send(":op!op@fake KICK %s %s :bye", channel, c.nick)
		}
	}
}

func (s *Server) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		c := &client{conn: conn, joined: map[string]bool{}, invited: map[string]bool{}}
		s.mu.Lock()
		s.clients[c] = true
		s.accepts++
		s.cond.Broadcast()
		s.mu.Unlock()
		go s.handle(c)
	}
}

func (c *client) send(format string, args ...any) {
	c.w.Lock()
	defer c.w.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c.conn, format+"\r\n", args...)
}

func (s *Server) handle(c *client) {
	defer func() {
		c.conn.Close()
		s.mu.Lock()
		delete(s.clients, c)
		s.cond.Broadcast()
		s.mu.Unlock()
	}()
	reader := bufio.NewReader(c.conn)
	capNegotiating := false
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		s.mu.Lock()
		s.received = append(s.received, line)
		s.cond.Broadcast()
		s.mu.Unlock()
		cmd, rest, _ := strings.Cut(line, " ")
		switch strings.ToUpper(cmd) {
		case "CAP":
			switch {
			case strings.HasPrefix(rest, "LS"):
				capNegotiating = true
				caps := "multi-prefix"
				if s.opts.SASLAccount != "" {
					caps += " sasl=PLAIN"
				}
				c.send(":fake CAP * LS :%s", caps)
			case strings.HasPrefix(rest, "REQ"):
				c.send(":fake CAP * ACK :sasl")
			case strings.HasPrefix(rest, "END"):
				capNegotiating = false
				s.welcome(c)
			}
		case "AUTHENTICATE":
			if rest == "PLAIN" {
				c.send("AUTHENTICATE +")
				continue
			}
			raw, _ := base64.StdEncoding.DecodeString(rest)
			parts := strings.Split(string(raw), "\x00")
			if len(parts) == 3 && parts[1] == s.opts.SASLAccount && parts[2] == s.opts.SASLPassword {
				c.sasl = true
				c.send(":fake 900 %s %s!u@h %s :You are now logged in", c.nick, c.nick, parts[1])
				c.send(":fake 903 %s :SASL authentication successful", c.nick)
			} else {
				c.send(":fake 904 %s :SASL authentication failed", c.nick)
			}
		case "NICK":
			nick := strings.TrimPrefix(rest, ":")
			taken := false
			for _, t := range s.opts.Taken {
				if strings.EqualFold(t, nick) {
					taken = true
				}
			}
			if taken {
				c.send(":fake 433 * %s :Nickname is already in use", nick)
				continue
			}
			s.mu.Lock()
			c.nick = nick
			s.mu.Unlock()
		case "USER":
			if !capNegotiating {
				s.welcome(c)
			}
		case "PING":
			c.send(":fake PONG fake %s", rest)
		case "PRIVMSG":
			target, text, _ := strings.Cut(rest, " ")
			text = strings.TrimPrefix(text, ":")
			switch {
			case strings.EqualFold(target, "NickServ"):
				fields := strings.Fields(text)
				if len(fields) == 3 && strings.EqualFold(fields[0], "IDENTIFY") && fields[1] == s.opts.NickServAccount &&
					fields[2] == s.opts.NickServPassword {
					c.identified = true
					c.send(":NickServ!svc@fake NOTICE %s :You are now identified for %s.", c.nick, fields[1])
				} else {
					c.send(":NickServ!svc@fake NOTICE %s :Password incorrect.", c.nick)
				}
			case s.opts.InviteBot != "" && strings.EqualFold(target, s.opts.InviteBot) && text == s.opts.InviteMessage:
				for _, ch := range s.opts.InviteOnly {
					c.invited[strings.ToLower(ch)] = true
					c.send(":%s!bot@fake INVITE %s :%s", s.opts.InviteBot, c.nick, ch)
				}
			}
		case "JOIN":
			name, _, _ := strings.Cut(rest, " ")
			lower := strings.ToLower(name)
			inviteOnly := false
			for _, ch := range s.opts.InviteOnly {
				if strings.EqualFold(ch, name) {
					inviteOnly = true
				}
			}
			if inviteOnly && !c.invited[lower] {
				c.send(":fake 473 %s %s :Cannot join channel (+i)", c.nick, name)
				continue
			}
			s.mu.Lock()
			c.joined[lower] = true
			s.cond.Broadcast()
			s.mu.Unlock()
			c.send(":%s!u@h JOIN %s", c.nick, name)
		case "QUIT":
			return
		}
	}
}

func (s *Server) welcome(c *client) {
	if c.registered || c.nick == "" {
		return
	}
	c.registered = true
	c.send(":fake 001 %s :Welcome to the fake network", c.nick)
}
