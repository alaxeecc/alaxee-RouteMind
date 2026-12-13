// 可选覆写，单独在 Clash Party 的本地配置中启用。关闭后恢复原配置。
function main(config) {
  if (!config || typeof config !== 'object' || Array.isArray(config)) return config
  config.dns = { ...config.dns, enable: false }
  // 关闭内置解析时，TUN 应将查询留给系统 DNS。
  if (config.tun) config.tun = { ...config.tun, 'dns-hijack': [] }
  return config
}
