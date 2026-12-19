package discovery

import "context"

// ServiceType is the LAN mDNS service type advertised by antportd.
const ServiceType = "_antport._tcp"

// ServiceInfo describes an advertised antportd Hub on the local network.
type ServiceInfo struct {
	InstanceName string
	Host         string
	Port         int
	Addrs        []string
	TXTRecords   map[string]string
}

// Advertiser announces antportd on the local network via Pure Go mDNS.
type Advertiser interface {
	Start(ctx context.Context, info ServiceInfo) error
	Stop() error
}

// Resolver discovers antportd instances on the local network for ant-agent.
type Resolver interface {
	Discover(ctx context.Context) ([]ServiceInfo, error)
}
