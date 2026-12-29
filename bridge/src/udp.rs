//! The UDP socket of a bridge that uses no relay and no lookup service, as a
//! custom transport of iroh.
//!
//! iroh's own IP transport sends where a frame of a connection tells it to:
//! it tells the other end the addresses of the host, and it probes each
//! address that the other end names. A connection of a key that is not the
//! peer's can name an address before the bridge closes it. Do not use the IP
//! transport in a bridge that must send to its peer alone.
//!
//! iroh asks this transport to send to an address only when the bridge dials
//! that address or a datagram came from it. iroh knows no local address of
//! this transport, so it tells the other end none.
//!
//! iroh keeps a record of each address that this transport reports, and it
//! has no call that frees one. Do not bound the records by giving one address
//! of iroh to more than one UDP address in turn: iroh then sends the
//! datagrams of a link to the UDP address that took the name last, and a
//! sender with no key chooses that address.

use std::{
    io,
    net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr},
    sync::Arc,
    task::{Context, Poll, ready},
};

use iroh::endpoint::transports::{
    CustomEndpoint, CustomSender, CustomTransport, RecvInfo, Transmit,
};
use iroh_base::CustomAddr;
use n0_watcher::Watchable;
use tokio::{io::ReadBuf, net::UdpSocket};

/// The number of this transport in an address of iroh. No registry holds it:
/// the address never leaves the process.
const ID: u64 = 0x5ea1_ab00_b41d_6e00;

/// The address of iroh for a UDP address: the bytes of the IP address, and
/// then the port.
pub fn addr(addr: SocketAddr) -> CustomAddr {
    let mut data = match addr.ip() {
        IpAddr::V4(ip) => ip.octets().to_vec(),
        IpAddr::V6(ip) => ip.octets().to_vec(),
    };
    data.extend(addr.port().to_be_bytes());
    CustomAddr::from_parts(ID, &data)
}

/// The UDP address of an address of this transport.
pub fn socket_addr(addr: &CustomAddr) -> Option<SocketAddr> {
    let (ip, port) = addr.data().split_last_chunk::<2>()?;
    let ip = match ip.len() {
        4 => IpAddr::from(Ipv4Addr::from(<[u8; 4]>::try_from(ip).ok()?)),
        16 => IpAddr::from(Ipv6Addr::from(<[u8; 16]>::try_from(ip).ok()?)),
        _ => return None,
    };
    (addr.id() == ID).then_some(SocketAddr::new(ip, u16::from_be_bytes(*port)))
}

#[derive(Debug)]
pub struct Udp {
    socket: Arc<UdpSocket>,
    /// Empty for ever. It lives as long as the socket, because iroh watches it.
    local: Watchable<Vec<CustomAddr>>,
}

impl Udp {
    /// Binds the socket. Call it in a runtime of tokio.
    pub fn bind(addr: SocketAddr) -> io::Result<Udp> {
        let socket = std::net::UdpSocket::bind(addr)?;
        socket.set_nonblocking(true)?;
        Ok(Udp {
            socket: Arc::new(UdpSocket::from_std(socket)?),
            local: Watchable::default(),
        })
    }

    pub fn port(&self) -> io::Result<u16> {
        Ok(self.socket.local_addr()?.port())
    }
}

impl CustomTransport for Udp {
    fn bind(&self) -> io::Result<Box<dyn CustomEndpoint>> {
        Ok(Box::new(Udp {
            socket: self.socket.clone(),
            local: self.local.clone(),
        }))
    }
}

impl CustomEndpoint for Udp {
    fn watch_local_addrs(&self) -> n0_watcher::Direct<Vec<CustomAddr>> {
        self.local.watch()
    }

    fn create_sender(&self) -> Arc<dyn CustomSender> {
        Arc::new(Sender(self.socket.clone()))
    }

    /// One datagram for each call.
    fn poll_recv(
        &mut self,
        cx: &mut Context,
        bufs: &mut [io::IoSliceMut<'_>],
        metas: &mut [noq_udp::RecvMeta],
        recv_infos: &mut [RecvInfo],
    ) -> Poll<io::Result<usize>> {
        let (Some(buf), Some(meta), Some(info)) =
            (bufs.first_mut(), metas.first_mut(), recv_infos.first_mut())
        else {
            return Poll::Ready(Ok(0));
        };
        let mut buf = ReadBuf::new(buf);
        let from = ready!(self.socket.poll_recv_from(cx, &mut buf))?;
        meta.len = buf.filled().len();
        meta.stride = meta.len;
        *info = RecvInfo::new(addr(from), None);
        Poll::Ready(Ok(1))
    }
}

#[derive(Debug)]
struct Sender(Arc<UdpSocket>);

impl CustomSender for Sender {
    fn is_valid_send_addr(&self, addr: &CustomAddr) -> bool {
        socket_addr(addr).is_some()
    }

    /// A datagram that the socket cannot take now is lost, as on a network:
    /// QUIC sends its content again. The senders of one socket share one
    /// place for a waker, so a sender that waited could wait for ever.
    fn poll_send(
        &self,
        _cx: &mut Context,
        dst: &CustomAddr,
        _src: Option<&CustomAddr>,
        transmit: &Transmit<'_>,
    ) -> Poll<io::Result<()>> {
        let Some(to) = socket_addr(dst) else {
            return Poll::Ready(Err(io::Error::other("no address of this transport")));
        };
        let size = transmit
            .segment_size
            .unwrap_or(transmit.contents.len())
            .max(1);
        for datagram in transmit.contents.chunks(size) {
            match self.0.try_send_to(datagram, to) {
                Err(e) if e.kind() != io::ErrorKind::WouldBlock => return Poll::Ready(Err(e)),
                _ => {}
            }
        }
        Poll::Ready(Ok(()))
    }
}
