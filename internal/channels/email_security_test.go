package channels

import (
	"context"
	"strings"
	"testing"
)

func TestMailSSRFBlocksPrivateAndMetadataIPs(t *testing.T) {
	prev := allowLoopbackMailForTest
	allowLoopbackMailForTest = false
	t.Cleanup(func() { allowLoopbackMailForTest = prev })

	blockedHosts := []string{
		"127.0.0.1:993",
		"[::1]:993",
		"169.254.169.254:993",
		"10.0.0.1:993",
		"172.16.0.5:993",
		"192.168.1.1:993",
		"100.64.0.1:993",
	}
	for _, host := range blockedHosts {
		conn, cleanup, err := dialMail(context.Background(), host)
		if err == nil {
			cleanup()
			conn.Close()
			t.Fatalf("expected SSRF block for %s, dial succeeded", host)
		}
	}
}

func TestEmailCRLFInjectionRejected(t *testing.T) {
	if _, err := quoteIMAP("user\r\nLOGOUT"); err == nil {
		t.Fatal("quoteIMAP accepted CRLF injection")
	}
	if _, err := quoteIMAP("user\x00null"); err == nil {
		t.Fatal("quoteIMAP accepted NUL byte")
	}
	if err := CheckEmailCredentials(context.Background(), "imap.example.org:993", "smtp.example.org:465", "u@example.org", "pass\r\nA002 LIST"); err == nil {
		t.Fatal("CheckEmailCredentials accepted CRLF password")
	}
}

func TestDecodeMIMEBodySkipsAttachmentsAndExtractsTextOrHTML(t *testing.T) {
	multipartMixed := "--BOUND\r\n" +
		"Content-Type: application/pdf; name=\"doc.pdf\"\r\n" +
		"Content-Disposition: attachment; filename=\"doc.pdf\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		"JVBERi0xLjQK\r\n" +
		"--BOUND\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n\r\n" +
		"Помогите настроить VPN в аудитории 305.\r\n" +
		"--BOUND--\r\n"
	text, err := decodeMIMEBody(`multipart/mixed; boundary="BOUND"`, "", strings.NewReader(multipartMixed))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "PDF") || !strings.Contains(text, "аудитории 305") {
		t.Fatalf("unexpected decoded MIME text: %q", text)
	}

	htmlOnly := "--HBOUND\r\n" +
		"Content-Type: image/png\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		"iVBORw0KGgo=\r\n" +
		"--HBOUND\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n\r\n" +
		"<html><head><style>.x{color:red}</style></head><body><p>Нужна справка&nbsp;об обучении</p></body></html>\r\n" +
		"--HBOUND--\r\n"
	htmlDecoded, err := decodeMIMEBody(`multipart/alternative; boundary="HBOUND"`, "", strings.NewReader(htmlOnly))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(htmlDecoded, "color:red") || !strings.Contains(htmlDecoded, "Нужна справка") {
		t.Fatalf("HTML fallback failed: %q", htmlDecoded)
	}
}

func TestParseEmailReplyTicketIDAndSubjectFormat(t *testing.T) {
	if id := parseEmailReplyTicketID("Re: [Заявка #42] Не работает VPN", "", ""); id != 42 {
		t.Fatalf("expected ticket 42 from subject, got %d", id)
	}
	if id := parseEmailReplyTicketID("Re: Проблема", "<flowops-ticket-77-1700000000@example.org>", ""); id != 77 {
		t.Fatalf("expected ticket 77 from In-Reply-To, got %d", id)
	}
	if id := parseEmailReplyTicketID("Re: Проблема", "", "<other@x> <flowops-ticket-91-123@example.org>"); id != 91 {
		t.Fatalf("expected ticket 91 from References, got %d", id)
	}
	if s := formatReplySubject(42, "Не работает Wi-Fi"); s != "Re: [Заявка #42] Не работает Wi-Fi" {
		t.Fatalf("unexpected formatted subject: %q", s)
	}
	if s := formatReplySubject(42, "Re: [Заявка #42] Не работает Wi-Fi"); strings.Count(s, "[Заявка #42]") != 1 {
		t.Fatalf("subject duplicated ticket tag: %q", s)
	}
}
