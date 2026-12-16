#![no_std]

static mut HEAP: [u8; 256 * 1024] = [0; 256 * 1024];
static mut HEAP_OFF: usize = 64;

#[panic_handler]
fn panic(_: &core::panic::PanicInfo) -> ! {
    loop {}
}

#[no_mangle]
pub extern "C" fn bonny_abi() -> u32 {
    1
}

#[no_mangle]
pub unsafe extern "C" fn bonny_alloc(len: u32) -> u32 {
    let len = len as usize;
    let start = HEAP_OFF;
    if start.saturating_add(len) > HEAP.len() {
        return 0;
    }
    HEAP_OFF = start + len;
    start as u32
}

#[no_mangle]
pub unsafe extern "C" fn bonny_free(_ptr: u32, _len: u32) {}

#[no_mangle]
pub unsafe extern "C" fn bonny_score(input_ptr: u32, input_len: u32) -> u64 {
    let slice = core::slice::from_raw_parts(input_ptr as *const u8, input_len as usize);
    let Some((title, candidates)) = parse_input(slice) else {
        return 0;
    };
    let (idx, dist) = best_candidate(title, candidates);
    let out_len = write_json(idx, dist);
    if out_len == 0 {
        return 0;
    }
    let ptr = bonny_alloc(out_len as u32);
    if ptr == 0 {
        return 0;
    }
    let src = OUT_BUF.as_ptr();
    let dst = HEAP.as_mut_ptr().add(ptr as usize);
    core::ptr::copy_nonoverlapping(src, dst, out_len);
    ((ptr as u64) << 32) | (out_len as u64)
}

static mut OUT_BUF: [u8; 48] = [0; 48];
static mut OUT_LEN: usize = 0;

fn write_json(idx: usize, dist: u32) -> usize {
    unsafe {
        OUT_LEN = 0;
        push(b'{');
        push(b'"');
        push(b'i');
        push(b'd');
        push(b'x');
        push(b'"');
        push(b':');
        push_decimal(idx);
        push(b',');
        push(b'"');
        push(b'd');
        push(b'i');
        push(b's');
        push(b't');
        push(b'"');
        push(b':');
        push_decimal(dist as usize);
        push(b'}');
        OUT_LEN
    }
}

fn push(b: u8) {
    unsafe {
        if OUT_LEN < OUT_BUF.len() {
            OUT_BUF[OUT_LEN] = b;
            OUT_LEN += 1;
        }
    }
}

fn push_decimal(mut v: usize) {
    let mut tmp = [0u8; 12];
    let mut n = 0usize;
    if v == 0 {
        push(b'0');
        return;
    }
    while v > 0 {
        tmp[n] = b'0' + (v % 10) as u8;
        v /= 10;
        n += 1;
    }
    while n > 0 {
        n -= 1;
        push(tmp[n]);
    }
}

fn parse_input(slice: &[u8]) -> Option<(&[u8], &[&[u8]])> {
    let mut parts = slice.split(|b| *b == b'\n');
    let title = trim(parts.next()?);
    let mut storage: [&[u8]; 1024] = [&[]; 1024];
    let mut count = 0usize;
    for line in parts {
        let line = trim(line);
        if line.is_empty() {
            continue;
        }
        if count >= storage.len() {
            break;
        }
        storage[count] = line;
        count += 1;
    }
    if count == 0 {
        return None;
    }
    Some((title, &storage[..count]))
}

fn trim(s: &[u8]) -> &[u8] {
    let mut start = 0usize;
    let mut end = s.len();
    while start < end && (s[start] == b' ' || s[start] == b'\t' || s[start] == b'\r') {
        start += 1;
    }
    while end > start && (s[end - 1] == b' ' || s[end - 1] == b'\t' || s[end - 1] == b'\r') {
        end -= 1;
    }
    &s[start..end]
}

fn best_candidate(title: &[u8], candidates: &[&[u8]]) -> (usize, u32) {
    let mut best_idx = 0usize;
    let mut best_dist = u32::MAX;
    for (i, cand) in candidates.iter().enumerate() {
        let d = levenshtein(title, cand) as u32;
        if d < best_dist {
            best_dist = d;
            best_idx = i;
        }
    }
    (best_idx, best_dist)
}

fn levenshtein(a: &[u8], b: &[u8]) -> usize {
    if b.len() > 400 || a.len() > 400 {
        return usize::MAX;
    }
    let mut prev = [0usize; 401];
    let mut curr = [0usize; 401];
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
        prev.copy_from_slice(&curr);
    }
    prev[b.len()]
}