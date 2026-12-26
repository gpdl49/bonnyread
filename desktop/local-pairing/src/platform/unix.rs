//! Unix domain socket endpoint (Linux, macOS).

use std::{ffi::CString, path::Path};

use tokio::net::UnixStream;

use crate::PairingError;

/// The service account's UID.
pub type ServiceId = u32;

pub(crate) fn check_path(path: &Path) -> Result<(), PairingError> {
    if path.is_absolute() {
        Ok(())
    } else {
        Err(PairingError::InvalidEndpoint)
    }
}

pub(crate) async fn open(path: &Path, service_uid: &ServiceId) -> Result<UnixStream, PairingError> {
    let stream = UnixStream::connect(path)
        .await
        .map_err(|_| PairingError::Unavailable)?;
    // The kernel records the credentials of the process that bound the
    // socket. Check them before sending anything.
    let peer = stream
        .peer_cred()
        .map_err(|_| PairingError::UnverifiedPeer)?;
    if peer.uid() != *service_uid {
        return Err(PairingError::UnverifiedPeer);
    }
    Ok(stream)
}

/// Resolves an OS account name to its UID from the system user database.
pub fn service_account(name: &str) -> Result<ServiceId, PairingError> {
    let name = CString::new(name).map_err(|_| PairingError::InvalidInput)?;
    let mut buffer = vec![0u8; 16 * 1024];
    let mut entry: libc::passwd = unsafe { std::mem::zeroed() };
    let mut result: *mut libc::passwd = std::ptr::null_mut();
    // SAFETY: every pointer refers to a live, correctly sized buffer, and
    // getpwnam_r writes only into them.
    let status = unsafe {
        libc::getpwnam_r(
            name.as_ptr(),
            &mut entry,
            buffer.as_mut_ptr().cast(),
            buffer.len(),
            &mut result,
        )
    };
    if status != 0 || result.is_null() {
        return Err(PairingError::UnknownServiceAccount);
    }
    Ok(entry.pw_uid)
}

/// The UID of this process, for tests and for a service that runs as the
/// signed-in user.
pub fn current_account() -> Result<ServiceId, PairingError> {
    // SAFETY: geteuid has no preconditions.
    Ok(unsafe { libc::geteuid() })
}
