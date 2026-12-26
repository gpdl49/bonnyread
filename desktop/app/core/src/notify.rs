//! Native OS notifications derived from the event stream while the app runs
//! (API-083). Only a few event types notify: decisions on requests, newly
//! paired devices, and changes in failing health checks.

use serde_json::Value;

/// A notification to show.
#[derive(Debug, PartialEq, Eq)]
pub struct Notice {
    pub title: String,
    pub body: String,
}

/// Remembers state between events so repeated health events stay quiet.
#[derive(Default)]
pub struct Notifier {
    health: Option<Vec<String>>,
}

impl Notifier {
    pub fn on_event(&mut self, event: &str, data: &str) -> Option<Notice> {
        let data: Value = serde_json::from_str(data).ok()?;
        match event {
            "request" => {
                let status = data["status"].as_str()?;
                let body = match status {
                    "approved" => "A request was approved.",
                    "declined" => "A request was declined.",
                    _ => return None,
                };
                Some(Notice {
                    title: "Bonnyread request".into(),
                    body: body.into(),
                })
            }
            "pairing.claimed" => {
                let device = data["device"]["name"]
                    .as_str()
                    .or_else(|| data["device"].as_str())
                    .unwrap_or("A device");
                Some(Notice {
                    title: "New device paired".into(),
                    body: format!("{} was paired with your account.", clean(device)),
                })
            }
            "health" => {
                let mut codes: Vec<String> = data["checks"]
                    .as_array()?
                    .iter()
                    .filter_map(|c| c["code"].as_str().or_else(|| c.as_str()).map(clean))
                    .collect();
                codes.sort();
                codes.dedup();
                let previous = self.health.replace(codes.clone());
                if previous.as_ref() == Some(&codes) {
                    return None;
                }
                let added: Vec<&String> = codes
                    .iter()
                    .filter(|c| !previous.as_ref().is_some_and(|p| p.contains(c)))
                    .collect();
                if added.is_empty() {
                    if codes.is_empty() && previous.is_some_and(|p| !p.is_empty()) {
                        return Some(Notice {
                            title: "Bonnyread health".into(),
                            body: "All health checks pass again.".into(),
                        });
                    }
                    return None;
                }
                Some(Notice {
                    title: "Bonnyread health".into(),
                    body: format!(
                        "Check failing: {}",
                        added
                            .iter()
                            .map(|s| s.as_str())
                            .collect::<Vec<_>>()
                            .join(", ")
                    ),
                })
            }
            _ => None,
        }
    }
}

/// Server text shown in an OS notification: printable and short.
fn clean(value: &str) -> String {
    value.chars().filter(|c| !c.is_control()).take(80).collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn notifications() {
        let mut n = Notifier::default();
        assert_eq!(
            n.on_event("request", r#"{"id":"r","status":"pending"}"#),
            None
        );
        assert_eq!(
            n.on_event("request", r#"{"id":"r","status":"approved"}"#)
                .unwrap()
                .body,
            "A request was approved."
        );
        assert_eq!(
            n.on_event(
                "pairing.claimed",
                r#"{"credentialId":"c","device":{"name":"Laptop\u0007"}}"#
            )
            .unwrap()
            .body,
            "Laptop was paired with your account."
        );
        assert_eq!(
            n.on_event("health", r#"{"checks":[{"code":"disk_low"}]}"#)
                .unwrap()
                .body,
            "Check failing: disk_low"
        );
        assert_eq!(
            n.on_event("health", r#"{"checks":[{"code":"disk_low"}]}"#),
            None
        );
        assert_eq!(
            n.on_event("health", r#"{"checks":[]}"#).unwrap().body,
            "All health checks pass again."
        );
        assert_eq!(n.on_event("health", r#"{"checks":[]}"#), None);
        assert_eq!(n.on_event("activity.progress", r#"{}"#), None);
        assert_eq!(n.on_event("request", "not json"), None);
    }
}
