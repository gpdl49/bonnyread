#![no_std]

#[panic_handler]
fn panic(_: &core::panic::PanicInfo) -> ! {
    loop {}
}

#[no_mangle]
pub extern "C" fn bonny_abi() -> u32 {
    1
}

/// Grow linear memory until the engine returns failure (memory cap or OOM).
#[no_mangle]
pub extern "C" fn bonny_fill_memory() {
    loop {
        if core::arch::wasm32::memory_grow(1) == core::usize::MAX {
            break;
        }
    }
}