#![no_std]

#[panic_handler]
fn panic(_: &core::panic::PanicInfo) -> ! {
    loop {}
}

/// bonny_run_loop blocks forever; the host must cancel via context deadline.
#[no_mangle]
pub extern "C" fn bonny_run_loop() {
    loop {}
}