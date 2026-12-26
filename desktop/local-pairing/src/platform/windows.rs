//! Windows named-pipe endpoint (API-091, API-095).

use std::{
    ffi::{c_void, OsStr},
    os::windows::{ffi::OsStrExt, io::RawHandle},
    path::Path,
    ptr::null_mut,
    time::Duration,
};

use tokio::{net::windows::named_pipe::NamedPipeClient, time::sleep};
use windows_sys::Win32::{
    Foundation::{
        CloseHandle, GetLastError, LocalFree, ERROR_ACCESS_DENIED, ERROR_FILE_NOT_FOUND,
        ERROR_INSUFFICIENT_BUFFER, ERROR_PIPE_BUSY, ERROR_SUCCESS, HANDLE, INVALID_HANDLE_VALUE,
    },
    Security::{
        Authorization::{
            ConvertSidToStringSidW, ConvertStringSidToSidW, GetSecurityInfo, SE_FILE_OBJECT,
        },
        EqualSid, GetTokenInformation, IsValidSid, LookupAccountNameW, TokenUser,
        OWNER_SECURITY_INFORMATION, PSID, SID_NAME_USE, TOKEN_QUERY, TOKEN_USER,
    },
    Storage::FileSystem::{
        CreateFileW, FILE_FLAG_OVERLAPPED, FILE_READ_ATTRIBUTES, FILE_READ_DATA, FILE_WRITE_DATA,
        OPEN_EXISTING, READ_CONTROL, SECURITY_IDENTIFICATION, SECURITY_SQOS_PRESENT, SYNCHRONIZE,
    },
    System::{
        Pipes::GetNamedPipeServerProcessId,
        Threading::{
            GetCurrentProcess, OpenProcess, OpenProcessToken, PROCESS_QUERY_LIMITED_INFORMATION,
        },
    },
};

use crate::PairingError;

/// The service account's SID in string form, such as the SID of
/// `NT SERVICE\bonnyread`.
pub type ServiceId = String;

const PIPE_PREFIX: &str = r"\\.\pipe\";

// The core's pipe DACL grants clients exactly these rights. GENERIC_WRITE
// would also request FILE_APPEND_DATA (FILE_CREATE_PIPE_INSTANCE) and fail.
const CLIENT_ACCESS: u32 =
    FILE_READ_DATA | FILE_WRITE_DATA | FILE_READ_ATTRIBUTES | READ_CONTROL | SYNCHRONIZE;

pub(crate) fn check_path(path: &Path) -> Result<(), PairingError> {
    let name = path.to_str().ok_or(PairingError::InvalidEndpoint)?;
    let valid = name.len() > PIPE_PREFIX.len()
        && name.len() <= 256
        && name[..PIPE_PREFIX.len()].eq_ignore_ascii_case(PIPE_PREFIX)
        && name[PIPE_PREFIX.len()..]
            .bytes()
            .all(|ch| ch.is_ascii_alphanumeric() || matches!(ch, b'-' | b'_' | b'.'));
    if valid {
        Ok(())
    } else {
        Err(PairingError::InvalidEndpoint)
    }
}

fn wide(value: &OsStr) -> Vec<u16> {
    value.encode_wide().chain(std::iter::once(0)).collect()
}

struct Handle(HANDLE);

impl Drop for Handle {
    fn drop(&mut self) {
        if !self.0.is_null() && self.0 != INVALID_HANDLE_VALUE {
            // SAFETY: the handle is owned by this wrapper.
            unsafe { CloseHandle(self.0) };
        }
    }
}

/// A SID allocated by the system with LocalAlloc.
struct LocalSid(PSID);

// SAFETY: the wrapper exclusively owns the allocation, which no thread-local
// state ties to the allocating thread, so it may move with the future that
// holds it across an await (Tauri commands run on a multi-threaded runtime).
unsafe impl Send for LocalSid {}

impl Drop for LocalSid {
    fn drop(&mut self) {
        if !self.0.is_null() {
            // SAFETY: allocated by ConvertStringSidToSidW.
            unsafe { LocalFree(self.0) };
        }
    }
}

fn parse_sid(sid: &str) -> Result<LocalSid, PairingError> {
    let text = wide(OsStr::new(sid));
    let mut parsed: PSID = null_mut();
    // SAFETY: text is NUL-terminated; parsed receives a LocalAlloc'd SID.
    if unsafe { ConvertStringSidToSidW(text.as_ptr(), &mut parsed) } == 0 {
        return Err(PairingError::UnknownServiceAccount);
    }
    Ok(LocalSid(parsed))
}

fn sid_string(sid: PSID) -> Result<String, PairingError> {
    let mut text: *mut u16 = null_mut();
    // SAFETY: sid is valid for the call; text receives a LocalAlloc'd string.
    if unsafe { IsValidSid(sid) } == 0 || unsafe { ConvertSidToStringSidW(sid, &mut text) } == 0 {
        return Err(PairingError::UnknownServiceAccount);
    }
    // SAFETY: text is a NUL-terminated UTF-16 string from the system.
    let value = unsafe {
        let len = (0..).take_while(|&i| *text.add(i) != 0).count();
        let value = String::from_utf16(std::slice::from_raw_parts(text, len));
        LocalFree(text.cast());
        value
    };
    value.map_err(|_| PairingError::UnknownServiceAccount)
}

pub(crate) async fn open(
    path: &Path,
    service_sid: &ServiceId,
) -> Result<NamedPipeClient, PairingError> {
    check_path(path)?;
    let expected = parse_sid(service_sid)?;
    let name = wide(path.as_os_str());
    let handle = loop {
        // Identification level lets the core read the client token but
        // never act as the user.
        // SAFETY: name is NUL-terminated and the other arguments are plain values.
        let handle = unsafe {
            CreateFileW(
                name.as_ptr(),
                CLIENT_ACCESS,
                0,
                null_mut(),
                OPEN_EXISTING,
                FILE_FLAG_OVERLAPPED | SECURITY_SQOS_PRESENT | SECURITY_IDENTIFICATION,
                null_mut(),
            )
        };
        if handle != INVALID_HANDLE_VALUE {
            break Handle(handle);
        }
        // SAFETY: reads the calling thread's last error.
        match unsafe { GetLastError() } {
            // All instances are busy; the caller's connect timeout bounds this.
            ERROR_PIPE_BUSY => sleep(Duration::from_millis(25)).await,
            ERROR_FILE_NOT_FOUND => return Err(PairingError::Unavailable),
            // The DACL admits only the service, elevated Administrators and
            // principals granted at install (API-093).
            ERROR_ACCESS_DENIED => return Err(PairingError::PeerNotAllowed),
            _ => return Err(PairingError::Unavailable),
        }
    };
    verify_server(handle.0, expected.0)?;
    let raw = handle.0 as RawHandle;
    std::mem::forget(handle);
    // SAFETY: raw is an owned overlapped pipe handle, transferred here.
    unsafe { NamedPipeClient::from_raw_handle(raw) }.map_err(|_| PairingError::Unavailable)
}

/// API-095: the pipe must belong to the service account before anything is
/// written. Only the service SID may create instances of the core's pipe, and
/// the core sets that SID as the owner, so a squatting process cannot
/// produce a matching owner without privileges that already outrank the
/// service. When this user may query the server process, its token user
/// must match as well.
fn verify_server(pipe: HANDLE, expected: PSID) -> Result<(), PairingError> {
    let mut owner: PSID = null_mut();
    let mut descriptor: *mut c_void = null_mut();
    // SAFETY: pipe is an open handle with READ_CONTROL; descriptor receives
    // a LocalAlloc'd security descriptor that owns owner.
    let status = unsafe {
        GetSecurityInfo(
            pipe,
            SE_FILE_OBJECT,
            OWNER_SECURITY_INFORMATION,
            &mut owner,
            null_mut(),
            null_mut(),
            null_mut(),
            &mut descriptor,
        )
    };
    if status != ERROR_SUCCESS {
        return Err(PairingError::UnverifiedPeer);
    }
    // SAFETY: owner points into descriptor, which is freed after the check.
    let owner_matches = !owner.is_null() && unsafe { EqualSid(owner, expected) } != 0;
    unsafe { LocalFree(descriptor) };
    if !owner_matches {
        return Err(PairingError::UnverifiedPeer);
    }

    let mut pid = 0u32;
    // SAFETY: pipe is a valid client pipe handle.
    if unsafe { GetNamedPipeServerProcessId(pipe, &mut pid) } == 0 || pid == 0 {
        return Err(PairingError::UnverifiedPeer);
    }
    // SAFETY: plain values; a null result means access was denied.
    let process = Handle(unsafe { OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid) });
    if process.0.is_null() {
        // Service processes usually deny non-administrators; the owner check
        // above already identifies the service.
        return Ok(());
    }
    match token_user(process.0) {
        Some(user) if unsafe { EqualSid(user.as_ptr(), expected) } != 0 => Ok(()),
        Some(_) => Err(PairingError::UnverifiedPeer),
        None => Ok(()),
    }
}

/// The token user of a process as an owned SID buffer, or None when this
/// user may not open the token.
fn token_user(process: HANDLE) -> Option<SidBuffer> {
    let mut token: HANDLE = null_mut();
    // SAFETY: process is open; token receives a new handle.
    if unsafe { OpenProcessToken(process, TOKEN_QUERY, &mut token) } == 0 {
        return None;
    }
    let token = Handle(token);
    let mut size = 0u32;
    // SAFETY: a size query with a null buffer.
    unsafe { GetTokenInformation(token.0, TokenUser, null_mut(), 0, &mut size) };
    if unsafe { GetLastError() } != ERROR_INSUFFICIENT_BUFFER || size == 0 {
        return None;
    }
    // u64 keeps TOKEN_USER suitably aligned.
    let mut buffer = vec![0u64; (size as usize).div_ceil(8)];
    // SAFETY: buffer holds at least size bytes.
    if unsafe {
        GetTokenInformation(
            token.0,
            TokenUser,
            buffer.as_mut_ptr().cast(),
            size,
            &mut size,
        )
    } == 0
    {
        return None;
    }
    // SAFETY: the system wrote a TOKEN_USER at the start of buffer; its Sid
    // points inside buffer, which SidBuffer keeps alive.
    let sid = unsafe { (*(buffer.as_ptr() as *const TOKEN_USER)).User.Sid };
    if sid.is_null() || unsafe { IsValidSid(sid) } == 0 {
        return None;
    }
    Some(SidBuffer {
        _buffer: buffer,
        sid,
    })
}

struct SidBuffer {
    _buffer: Vec<u64>,
    sid: PSID,
}

impl SidBuffer {
    fn as_ptr(&self) -> PSID {
        self.sid
    }
}

/// Resolves an account name such as `NT SERVICE\bonnyread` to its SID.
pub fn service_account(name: &str) -> Result<ServiceId, PairingError> {
    let account = wide(OsStr::new(name));
    let (mut sid_len, mut domain_len, mut kind) = (0u32, 0u32, 0 as SID_NAME_USE);
    // SAFETY: a size query; the system writes only the lengths.
    unsafe {
        LookupAccountNameW(
            null_mut(),
            account.as_ptr(),
            null_mut(),
            &mut sid_len,
            null_mut(),
            &mut domain_len,
            &mut kind,
        )
    };
    if sid_len == 0 {
        return Err(PairingError::UnknownServiceAccount);
    }
    let mut sid = vec![0u64; (sid_len as usize).div_ceil(8)];
    let mut domain = vec![0u16; domain_len.max(1) as usize];
    // SAFETY: both buffers have the sizes the first call reported.
    let ok = unsafe {
        LookupAccountNameW(
            null_mut(),
            account.as_ptr(),
            sid.as_mut_ptr().cast(),
            &mut sid_len,
            domain.as_mut_ptr(),
            &mut domain_len,
            &mut kind,
        )
    };
    if ok == 0 {
        return Err(PairingError::UnknownServiceAccount);
    }
    sid_string(sid.as_mut_ptr().cast())
}

/// The SID of the user running this process.
pub fn current_account() -> Result<ServiceId, PairingError> {
    // SAFETY: the pseudo-handle needs no closing.
    let user =
        token_user(unsafe { GetCurrentProcess() }).ok_or(PairingError::UnknownServiceAccount)?;
    sid_string(user.as_ptr())
}
