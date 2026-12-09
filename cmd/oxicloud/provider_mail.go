package main

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/mail"
	"net/smtp"
	"time"
)

type signInMessage struct{ mailbox, link string }

type signInMail struct{ queued chan signInMessage }

func openSignInMail(ctx context.Context, address, from string, fixtureLoopback bool) (*signInMail, error) {
	host, port, err := net.SplitHostPort(address)
	sender, senderErr := mail.ParseAddress(from)
	if err != nil || host == "" || port == "" || senderErr != nil || sender.Address != from {
		return nil, errors.New("magic link requires an explicit SMTP address and sender")
	}
	plaintext := fixtureLoopback && net.ParseIP(host).IsLoopback()
	queue := &signInMail{make(chan signInMessage, 32)}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case message := <-queue.queued:
				if err := deliverSignInMail(ctx, address, host, from, plaintext, message); err != nil {
					if ctx.Err() == nil {
						slog.Warn("sign-in mail delivery failed")
					}
				}
			}
		}
	}()
	return queue, nil
}

func (m *signInMail) EnqueueSignIn(ctx context.Context, mailbox, link string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case m.queued <- signInMessage{mailbox, link}:
		return nil
	default:
		return errors.New("sign-in mail queue full")
	}
}

func deliverSignInMail(ctx context.Context, address, host, from string, plaintext bool, message signInMessage) error {
	return deliverMail(ctx, address, host, from, plaintext, message.mailbox, "Sign in to OxiCloud", message.link)
}

func deliverMail(ctx context.Context, address, host, from string, plaintext bool, recipient, subject, text string) error {
	timeout, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(timeout, "tcp", address)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := timeout.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer client.Close()
	if !plaintext {
		if err := client.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if err := client.Mail(from); err != nil {
		return err
	}
	if err := client.Rcpt(recipient); err != nil {
		return err
	}
	body, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := body.Write([]byte("From: " + from + "\r\nTo: " + recipient +
		"\r\nSubject: " + subject + "\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + text + "\r\n")); err != nil {
		return err
	}
	return body.Close()
}
