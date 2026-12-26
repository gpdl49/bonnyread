//! Server-sent events through the native transport (API-060..API-067,
//! API-080). The stream carries the device bearer, never a query-string
//! credential, and resumes with `Last-Event-ID` so the server replays
//! missed events or sends `reset` (API-065).

use std::time::Duration;

use serde::Serialize;
use tokio::{sync::mpsc, time::sleep};

use crate::{transport::NativeClient, Error};

const DEFAULT_RETRY: Duration = Duration::from_millis(3000);
const MAX_RETRY: Duration = Duration::from_secs(30);
const MAX_EVENT: usize = 1024 * 1024;

#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
#[serde(tag = "kind", rename_all = "kebab-case")]
pub enum StreamMessage {
    /// A connection was established (EventSource `open`).
    Open,
    /// One dispatched event.
    Event {
        id: String,
        event: String,
        data: String,
    },
    /// The connection dropped; a reconnect follows (EventSource `error`).
    Error,
}

/// Incremental `text/event-stream` parser (WHATWG HTML §9.2.6).
#[derive(Default)]
pub struct SseParser {
    buffer: Vec<u8>,
    data: String,
    event: String,
    has_data: bool,
    /// The last event ID, kept across events and reconnects.
    pub last_id: String,
    /// A `retry:` hint from the server.
    pub retry: Option<Duration>,
}

impl SseParser {
    /// Feeds bytes and returns the events completed by them.
    pub fn feed(&mut self, chunk: &[u8]) -> Result<Vec<StreamMessage>, Error> {
        self.buffer.extend_from_slice(chunk);
        let mut out = Vec::new();
        while let Some(pos) = self.buffer.iter().position(|b| *b == b'\n' || *b == b'\r') {
            // Treat CRLF as one terminator. A trailing lone CR waits for more.
            let mut end = pos + 1;
            if self.buffer[pos] == b'\r' {
                match self.buffer.get(pos + 1) {
                    Some(b'\n') => end += 1,
                    Some(_) => {}
                    None => break,
                }
            }
            let line: Vec<u8> = self.buffer.drain(..end).take(pos).collect();
            let line = String::from_utf8_lossy(&line).into_owned();
            self.line(&line, &mut out);
        }
        if self.buffer.len() + self.data.len() > MAX_EVENT {
            return Err(Error::Protocol);
        }
        Ok(out)
    }

    fn line(&mut self, line: &str, out: &mut Vec<StreamMessage>) {
        if line.is_empty() {
            if self.has_data {
                out.push(StreamMessage::Event {
                    id: self.last_id.clone(),
                    event: if self.event.is_empty() {
                        "message".into()
                    } else {
                        std::mem::take(&mut self.event)
                    },
                    data: std::mem::take(&mut self.data),
                });
            }
            self.data.clear();
            self.event.clear();
            self.has_data = false;
            return;
        }
        if line.starts_with(':') {
            return; // Heartbeat comment.
        }
        let (field, value) = match line.split_once(':') {
            Some((field, value)) => (field, value.strip_prefix(' ').unwrap_or(value)),
            None => (line, ""),
        };
        match field {
            "data" => {
                if self.has_data {
                    self.data.push('\n');
                }
                self.data.push_str(value);
                self.has_data = true;
            }
            "event" => self.event = value.into(),
            "id" if !value.contains('\0') => self.last_id = value.into(),
            "retry" => {
                if let Ok(ms) = value.parse::<u64>() {
                    self.retry = Some(Duration::from_millis(ms));
                }
            }
            _ => {}
        }
    }

    /// Drops a partial event after a disconnect; the ID survives.
    pub fn reset_connection(&mut self) {
        self.buffer.clear();
        self.data.clear();
        self.event.clear();
        self.has_data = false;
    }
}

/// Streams `path` (for example `/api/v1/events?topics=requests`) until the
/// receiver is dropped, reconnecting with `Last-Event-ID`. A 401 or 403 ends
/// the stream: the credential was revoked.
pub async fn run(
    client: &NativeClient,
    path: &str,
    last_event_id: Option<String>,
    sink: mpsc::Sender<StreamMessage>,
) -> Result<(), Error> {
    if !path.starts_with("/api/v1/events") {
        return Err(Error::InvalidRequest);
    }
    let mut parser = SseParser {
        last_id: last_event_id.unwrap_or_default(),
        ..Default::default()
    };
    let mut failures = 0u32;
    loop {
        if sink.is_closed() {
            return Ok(());
        }
        let mut headers = vec![("accept".to_owned(), "text/event-stream".to_owned())];
        if !parser.last_id.is_empty() {
            headers.push(("last-event-id".to_owned(), parser.last_id.clone()));
        }
        match client.open_stream(path, &headers).await {
            Ok(mut response) if response.status() == reqwest::StatusCode::OK => {
                failures = 0;
                if sink.send(StreamMessage::Open).await.is_err() {
                    return Ok(());
                }
                while let Ok(Some(chunk)) = response.chunk().await {
                    for message in parser.feed(&chunk)? {
                        if sink.send(message).await.is_err() {
                            return Ok(());
                        }
                    }
                }
            }
            Ok(response) if matches!(response.status().as_u16(), 401 | 403) => {
                let _ = sink.send(StreamMessage::Error).await;
                return Err(Error::Rejected(response.status().as_u16()));
            }
            Ok(_) | Err(_) => failures = failures.saturating_add(1),
        }
        parser.reset_connection();
        if sink.send(StreamMessage::Error).await.is_err() {
            return Ok(());
        }
        // The server's retry hint, backed off exponentially on failures
        // and capped at 30 s (API-103).
        let base = parser.retry.unwrap_or(DEFAULT_RETRY);
        let delay = base.saturating_mul(1 << failures.min(4)).min(MAX_RETRY);
        sleep(delay).await;
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn event(id: &str, event: &str, data: &str) -> StreamMessage {
        StreamMessage::Event {
            id: id.into(),
            event: event.into(),
            data: data.into(),
        }
    }

    #[test]
    fn parses_framing_across_chunks() {
        let mut parser = SseParser::default();
        assert_eq!(parser.feed(b"retry: 3000\n\n").unwrap(), vec![]);
        assert_eq!(parser.retry, Some(Duration::from_millis(3000)));
        assert_eq!(parser.feed(b": heartbeat\n\nid: 4").unwrap(), vec![]);
        let got = parser
            .feed(b"2\r\nevent: resource.changed\r\ndata: {\"a\":\r\ndata: 1}\r\n\r\n")
            .unwrap();
        assert_eq!(got, vec![event("42", "resource.changed", "{\"a\":\n1}")]);
        // The ID persists; a nameless event is "message".
        assert_eq!(
            parser.feed(b"data:x\n\n").unwrap(),
            vec![event("42", "message", "x")]
        );
        // A partial event is dropped on reconnect, the ID kept.
        parser.feed(b"id: 43\ndata: partial").unwrap();
        parser.reset_connection();
        assert_eq!(parser.last_id, "43");
        assert_eq!(
            parser.feed(b"event: reset\ndata: {}\n\n").unwrap(),
            vec![event("43", "reset", "{}")]
        );
    }

    #[test]
    fn lone_cr_waits_for_the_next_byte() {
        let mut parser = SseParser::default();
        assert_eq!(parser.feed(b"data: a\r").unwrap(), vec![]);
        assert_eq!(
            parser.feed(b"\r\n").unwrap(),
            vec![event("", "message", "a")]
        );
    }

    #[test]
    fn oversized_event_is_rejected() {
        let mut parser = SseParser::default();
        let big = vec![b'x'; MAX_EVENT + 1];
        assert_eq!(parser.feed(&big), Err(Error::Protocol));
    }
}
