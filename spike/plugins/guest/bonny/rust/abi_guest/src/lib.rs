#![no_std]

static mut HEAP: [u8; 32 * 1024] = [0; 32 * 1024];
static mut HEAP_OFF: usize = 64;

#[panic_handler]
fn panic(_: &core::panic::PanicInfo) -> ! {
    loop {}
}

#[link(wasm_import_module = "bonny")]
extern "C" {
    fn log(level: i32, ptr: i32, len: i32);
    fn kv_set(key_ptr: i32, key_len: i32, val_ptr: i32, val_len: i32) -> i32;
    fn kv_get(key_ptr: i32, key_len: i32, out_ptr: i32, out_cap: i32) -> i64;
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

/// Reads JSON `{"key":"k","value":"v"}`, writes via kv_set, logs, reads back.
#[no_mangle]
pub unsafe extern "C" fn bonny_roundtrip(input_ptr: u32, input_len: u32) -> u64 {
    let input = core::slice::from_raw_parts(input_ptr as *const u8, input_len as usize);
  let msg = b"roundtrip";
    log(2, msg.as_ptr() as i32, msg.len() as i32);
    let (key, val) = parse_kv_json(input);
    if key.is_empty() {
        return 0;
    }
    if kv_set(key.as_ptr() as i32, key.len() as i32, val.as_ptr() as i32, val.len() as i32) != 0 {
        return 0;
    }
    let scratch = bonny_alloc(256);
    if scratch == 0 {
        return 0;
    }
    let packed = kv_get(key.as_ptr() as i32, key.len() as i32, scratch as i32, 256);
    let out_len = (packed & 0xffff_ffff) as usize;
    let out_ptr = (packed >> 32) as u32;
    if out_len == 0 || out_ptr == 0 {
        return 0;
    }
    let read = core::slice::from_raw_parts(out_ptr as *const u8, out_len);
    let ptr = bonny_alloc(out_len as u32);
    if ptr == 0 {
        return 0;
    }
    core::ptr::copy_nonoverlapping(read.as_ptr(), HEAP.as_mut_ptr().add(ptr as usize), out_len);
    ((ptr as u64) << 32) | (out_len as u64)
}

fn parse_kv_json(input: &[u8]) -> (&[u8], &[u8]) {
    // minimal parser for {"key":"...","value":"..."}
    let key_marker = b"\"key\":\"";
    let val_marker = b"\"value\":\"";
    let key_start = find_subslice(input, key_marker).map(|i| i + key_marker.len());
    let val_start = find_subslice(input, val_marker).map(|i| i + val_marker.len());
    let (Some(ks), Some(vs)) = (key_start, val_start) else {
        return (&[], &[]);
    };
    let key_end = input[ks..].iter().position(|&c| c == b'"').map(|p| ks + p).unwrap_or(ks);
    let val_end = input[vs..].iter().position(|&c| c == b'"').map(|p| vs + p).unwrap_or(vs);
    (&input[ks..key_end], &input[vs..val_end])
}

fn find_subslice(hay: &[u8], needle: &[u8]) -> Option<usize> {
    hay.windows(needle.len()).position(|w| w == needle)
}