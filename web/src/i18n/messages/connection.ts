import { defineMessages } from "@/i18n/define"

export const connection = defineMessages({
  en: {
    title: "Node connections",
    description:
      "Configure this gateway here, then open the other gateway and configure its side. Save and restart each node; they find each other and merge their configuration automatically.",
    enabled: "Enable two-node cluster",
    identity: "Node identities",
    identityHint:
      "Use the same cluster ID on both gateways, and swap the local and peer identities.",
    locked:
      "Node identities are fixed while this cluster is enabled. Mode, preferred primary, addresses and credentials can still be changed.",
    nodeId: "This node ID",
    id: "Cluster ID",
    peerId: "Peer node ID",
    traffic: "Traffic",
    trafficHint:
      "Use the same mode and preferred primary on both nodes; otherwise they report a configuration error.",
    mode: "Mode",
    mode_failover: "Failover",
    mode_active: "Active-active",
    modeHint_failover:
      "The upstream OpenWrt router sends traffic to one node; the other takes over if it fails.",
    modeHint_active:
      "Both nodes forward at all times; no router is involved. Spread clients yourself, e.g. with DNS round robin.",
    primary: "Preferred primary node ID",
    primaryHint:
      "One of the two node IDs. It takes the traffic first; after a takeover traffic stays on the other node until you switch back.",
    peer: "Peer connection",
    peerHint:
      "Configuration and heartbeats travel directly between the LAN addresses below over a dedicated encrypted link, not through the management interface or a reverse proxy. The addresses are also what self and the node IDs stand for in rules, and the destinations used by the upstream router.",
    address: "This node LAN IPv4",
    peerAddress: "Peer LAN IPv4",
    peerPort: "Peer link port",
    peerPortHint:
      "Private node-to-node port on the LAN addresses above; default 9091. Use the same value on both nodes and a different port from the management interface. Allow it in the firewall only between the two nodes.",
    peerToken: "Shared peer secret",
    tokenHint:
      "Use the same random secret of at least 32 characters on both nodes. It also encrypts and authenticates the peer link, so no certificate files are needed. Change it on both nodes together.",
    caHint: "Path on this gateway. Leave empty to use the system trust store.",
    upstream: "Upstream OpenWrt",
    upstreamHint:
      "Failover mode only. Use the router’s existing API and named forwarding rules. Saving or testing this form does not change the router.",
    routerUrl: "OpenWrt ubus URL",
    username: "Router username",
    password: "Router password",
    caFile: "Router CA certificate path (optional)",
    redirects: "Managed forwarding sections",
    redirectsHint:
      "Existing UCI section names, separated by commas or spaces; for example dmz. Use the same sections on both nodes.",
    pollInterval: "Heartbeat interval (seconds)",
    failoverAfter: "Failover delay (seconds)",
    keepSecret: "Configured; leave empty to keep",
    save: "Save connection settings",
    saved: "Connection settings saved",
    pending:
      "Saved settings are waiting for a restart. The status below still describes the running configuration.",
    test: "Test saved peer connection",
    testHint:
      "Save changes first. The peer must already be running with matching settings. This checks authentication and identity without exchanging configuration.",
    testSuccess: "Peer connection, authentication and node identity verified",
  },
  zh: {
    title: "节点连接配置",
    description:
      "在此配置本机，再打开另一台网关配置对端。两台节点分别保存并重启后，会自动互联并合并配置。",
    enabled: "启用双节点集群",
    identity: "节点身份",
    identityHint: "两台网关使用相同的集群 ID，本机与对端身份互换。",
    locked:
      "集群启用后，节点身份固定；仍可修改集群模式、首选主节点、连接地址和凭据。",
    nodeId: "本机节点 ID",
    id: "集群 ID",
    peerId: "对端节点 ID",
    traffic: "流量",
    trafficHint:
      "两台节点需使用相同的集群模式和首选主节点，否则会报告配置错误。",
    mode: "集群模式",
    mode_failover: "主备",
    mode_active: "双活",
    modeHint_failover:
      "由上游 OpenWrt 路由器把流量发给其中一台节点，另一台在其故障时接管。",
    modeHint_active:
      "两台节点始终同时转发，不涉及路由器；客户端的分配由外部负责，例如 DNS 轮询。",
    primary: "首选主节点 ID",
    primaryHint:
      "填写两台节点之一的 ID，它优先承接流量；接管发生后流量会留在另一台，直到手动切回。",
    peer: "对端连接",
    peerHint:
      "配置和心跳通过专用加密链路在下方 LAN 地址之间直接传输，不经过管理界面或反向代理。规则中的 self 和节点 ID 即代表这些地址，它们同时也是上游路由器的转发目标。",
    address: "本机 LAN IPv4",
    peerAddress: "对端 LAN IPv4",
    peerPort: "节点互联端口",
    peerPortHint:
      "在上方 LAN 地址上监听的节点间专用端口，默认 9091。两台节点需使用相同端口，且不能与管理界面端口相同；防火墙仅允许两台节点之间访问该端口。",
    peerToken: "节点共享密钥",
    tokenHint:
      "两台节点使用相同的随机密钥，至少 32 个字符；该密钥同时用于节点互联链路的加密与双向认证，无需证书文件。更换时需要同步修改两台节点。",
    caHint: "填写本机上的证书路径；留空则使用系统信任的证书。",
    upstream: "上游 OpenWrt",
    upstreamHint:
      "仅用于主备模式。使用路由器已有 API 和已命名的转发规则。保存或测试此表单不会修改路由器。",
    routerUrl: "OpenWrt ubus 地址",
    username: "路由器用户名",
    password: "路由器密码",
    caFile: "路由器 CA 证书路径（可选）",
    redirects: "受管转发规则名称",
    redirectsHint:
      "填写已有 UCI 配置段名称，多个名称用逗号或空格分隔，例如 dmz；两台节点需填写相同名称。",
    pollInterval: "心跳间隔（秒）",
    failoverAfter: "故障接管等待（秒）",
    keepSecret: "已配置，留空保留",
    save: "保存连接配置",
    saved: "连接配置已保存",
    pending: "新配置已保存，重启后生效。下方运行状态仍对应当前正在使用的配置。",
    test: "测试已保存的对端连接",
    testHint:
      "请先保存修改。对端需已运行匹配的配置；测试仅验证连接、认证和节点身份，不交换配置。",
    testSuccess: "对端连接、认证及节点身份验证通过",
  },
})
