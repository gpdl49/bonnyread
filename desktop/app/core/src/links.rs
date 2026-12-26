//! `bonnyread://` deep links (API-083, API-099, API-102).

use url::Url;
use uuid::Uuid;

use crate::Error;

#[derive(Debug, PartialEq, Eq)]
pub enum DeepLink {
    /// `bonnyread://pair?s=<serverId>&u=<url1>,<url2>&fp=<sha256>&c=<secret>`
    Pair {
        server_id: Uuid,
        urls: Vec<String>,
        fingerprint: Option<String>,
        secret: String,
    },
    /// `bonnyread://auth?code=<exchange code>&state=<state>` (native OIDC).
    Auth { code: String, state: Option<String> },
    /// `bonnyread://open`: bring the window forward.
    Open,
}

pub fn parse(link: &str) -> Result<DeepLink, Error> {
    let url = Url::parse(link).map_err(|_| Error::InvalidUrl)?;
    if url.scheme() != "bonnyread" {
        return Err(Error::InvalidUrl);
    }
    // bonnyread://pair?… parses with "pair" as the host.
    let action = url
        .host_str()
        .unwrap_or_else(|| url.path().trim_matches('/'));
    let query = |key: &str| {
        url.query_pairs()
            .find(|(k, _)| k == key)
            .map(|(_, v)| v.into_owned())
    };
    match action {
        "pair" => {
            let server_id = query("s")
                .and_then(|s| Uuid::parse_str(&s).ok())
                .ok_or(Error::InvalidUrl)?;
            let urls: Vec<String> = query("u")
                .unwrap_or_default()
                .split(',')
                .map(str::trim)
                .filter(|u| !u.is_empty())
                .map(crate::transport::normalise_url)
                .collect::<Result<_, _>>()?;
            let secret = query("c")
                .filter(|c| !c.is_empty() && c.len() <= 256)
                .ok_or(Error::InvalidUrl)?;
            if urls.is_empty() || urls.len() > 8 {
                return Err(Error::InvalidUrl);
            }
            Ok(DeepLink::Pair {
                server_id,
                urls,
                fingerprint: query("fp").filter(|f| !f.is_empty()),
                secret,
            })
        }
        "auth" => Ok(DeepLink::Auth {
            code: query("code")
                .filter(|c| !c.is_empty() && c.len() <= 512)
                .ok_or(Error::InvalidUrl)?,
            state: query("state"),
        }),
        "open" | "" => Ok(DeepLink::Open),
        _ => Err(Error::InvalidUrl),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn pair_links() {
        let id = "d33d3799-4135-4df7-b3b3-caa6ddb97107";
        let link = format!("bonnyread://pair?s={id}&u=http://127.0.0.1:7979,https://media.example/br&fp=ab12&c=SECRET");
        assert_eq!(
            parse(&link).unwrap(),
            DeepLink::Pair {
                server_id: id.parse().unwrap(),
                urls: vec![
                    "http://127.0.0.1:7979/".into(),
                    "https://media.example/br/".into()
                ],
                fingerprint: Some("ab12".into()),
                secret: "SECRET".into(),
            }
        );
        for bad in [
            "bonnyread://pair?u=http://x&c=s".to_string(),
            format!("bonnyread://pair?s={id}&c=s"),
            format!("bonnyread://pair?s={id}&u=file:///etc&c=s"),
            format!("bonnyread://pair?s={id}&u=http://x"),
            format!("https://pair?s={id}&u=http://x&c=s"),
            "bonnyread://wipe".into(),
        ] {
            assert_eq!(parse(&bad), Err(Error::InvalidUrl), "{bad}");
        }
    }

    #[test]
    fn auth_and_open_links() {
        assert_eq!(
            parse("bonnyread://auth?code=abc&state=xyz").unwrap(),
            DeepLink::Auth {
                code: "abc".into(),
                state: Some("xyz".into())
            }
        );
        assert_eq!(parse("bonnyread://open").unwrap(), DeepLink::Open);
        assert_eq!(parse("bonnyread://auth"), Err(Error::InvalidUrl));
    }
}
