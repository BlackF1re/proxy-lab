//go:build router_lite

package proxies

// Supported by the full desktop build, not the low-footprint router payload.
func SupportsBuildProtocol(name string) bool{
 switch name{case "tailscale","zerotier","easytier":return false}
 return true
}
