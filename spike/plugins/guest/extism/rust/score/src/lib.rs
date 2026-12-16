use extism_pdk::*;
use serde::{Deserialize, Serialize};

#[derive(Deserialize)]
struct ScoreInput {
    title: String,
    candidates: Vec<String>,
}

#[derive(Serialize)]
struct ScoreOutput {
    idx: usize,
    dist: u32,
}

#[plugin_fn]
pub fn score_subtitles(input: String) -> FnResult<String> {
    let req: ScoreInput = serde_json::from_str(&input)?;
    let mut best_idx = 0usize;
    let mut best_dist = u32::MAX;
    let title = req.title.to_lowercase();
    for (i, cand) in req.candidates.iter().enumerate() {
        let d = strsim_levenshtein(&title, &cand.to_lowercase()) as u32;
        if d < best_dist {
            best_dist = d;
            best_idx = i;
        }
    }
    Ok(serde_json::to_string(&ScoreOutput {
        idx: best_idx,
        dist: best_dist,
    })?)
}

fn strsim_levenshtein(a: &str, b: &str) -> usize {
    let a = a.as_bytes();
    let b = b.as_bytes();
    let mut prev = vec![0usize; b.len() + 1];
    let mut curr = vec![0usize; b.len() + 1];
    for (j, _) in b.iter().enumerate() {
        prev[j + 1] = j + 1;
    }
    for (i, ca) in a.iter().enumerate() {
        curr[0] = i + 1;
        for (j, cb) in b.iter().enumerate() {
            let cost = if ca == cb { 0 } else { 1 };
            curr[j + 1] = (prev[j + 1] + 1)
                .min(curr[j] + 1)
                .min(prev[j] + cost);
        }
        std::mem::swap(&mut prev, &mut curr);
    }
    prev[b.len()]
}