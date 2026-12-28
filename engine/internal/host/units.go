package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

const (
	unitDir        = "/etc/systemd/system/"
	engineUnit     = "sellright.service"
	storefrontUnit = "sellright-storefront.service"
	backupUnit     = "sellright-backup.service"
	backupTimer    = "sellright-backup.timer"
)

// confined is what neither service needs and so does not get.
const confined = `NoNewPrivileges=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectSystem=strict
ProtectHome=yes
ProtectClock=yes
ProtectHostname=yes
ProtectKernelLogs=yes
ProtectKernelModules=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
SystemCallArchitectures=native
UMask=0077
Restart=always
RestartSec=2
`

const engineService = `[Unit]
Description=SellRight
Documentation=https://github.com/Orthic-Labs/sellright
After=network-online.target postgresql.service
Wants=network-online.target
StartLimitIntervalSec=0

[Service]
User=` + serviceUser + `
Group=` + serviceUser + `
Environment=DOTENV_CONFIG_PATH=` + settingsFile + `
WorkingDirectory=` + dataDir + `
ExecStart=` + currentLink + `/` + program + ` worker
ReadWritePaths=` + dataDir + `
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
LimitNOFILE=65536
TimeoutStopSec=30
` + confined + `
[Install]
WantedBy=multi-user.target
`

const storefrontService = `[Unit]
Description=SellRight storefront
After=` + engineUnit + `
StartLimitIntervalSec=0

[Service]
DynamicUser=yes
# Page files of earlier versions, for pages that are open during an update.
StateDirectory=sellright-storefront
Environment=SELLRIGHT_KEPT_FILES=%S/sellright-storefront
EnvironmentFile=` + storefrontFile + `
WorkingDirectory=` + currentLink + `/storefront
ExecStart=` + currentLink + `/storefront/node server/entry.express.js
CapabilityBoundingSet=
TimeoutStopSec=15
` + confined + `
[Install]
WantedBy=multi-user.target
`

const backupService = `[Unit]
Description=SellRight nightly backup
After=` + engineUnit + `

[Service]
Type=oneshot
ExecStart=` + launcher + ` backup --nightly
`

const backupSchedule = `[Unit]
Description=SellRight nightly backup

[Timer]
OnCalendar=*-*-* 03:15:00
RandomizedDelaySec=45m
Persistent=true

[Install]
WantedBy=timers.target
`

const launcherText = "#!/bin/sh\nexec " + currentLink + "/" + program + " host \"$@\"\n"

// units writes this version's own service files. An update calls it on the release it moves to, and again on the one it goes
// back to.
func (h *Host) units([]string) error {
	shop := exists(storefrontFile)
	files := []struct {
		path, text string
		mode       fs.FileMode
	}{
		{unitDir + engineUnit, engineService, 0o644}, {unitDir + backupUnit, backupService, 0o644}, {unitDir + backupTimer, backupSchedule, 0o644},
		{launcher, launcherText, 0o755},
	}
	if shop {
		files = append(files, struct {
			path, text string
			mode       fs.FileMode
		}{unitDir + storefrontUnit, storefrontService, 0o644})
	}
	for _, f := range files {
		if err := write(f.path, []byte(f.text), f.mode, ""); err != nil {
			return err
		}
	}
	if err := h.systemctl("daemon-reload"); err != nil {
		return err
	}
	enable := []string{"enable", engineUnit, backupTimer}
	if shop {
		enable = append(enable, storefrontUnit)
	}
	return errors.Join(h.systemctl(enable...), h.systemctl("start", backupTimer))
}

// services are the units that run all the time.
func services() []string {
	if exists(storefrontFile) {
		return []string{engineUnit, storefrontUnit}
	}
	return []string{engineUnit}
}

// start (re)starts everything and waits until it answers as version.
func (h *Host) start(version string) error {
	settings, err := read(settingsFile)
	if err != nil {
		return err
	}
	if err := h.systemctl(append([]string{"restart"}, services()...)...); err != nil {
		return err
	}
	if err := h.ready(version, readyWait); err != nil {
		return err
	}
	if !exists(storefrontFile) {
		return nil
	}
	return h.storefrontReady(firstName(settings["SELLRIGHT_STOREFRONT_DOMAINS"]), readyWait)
}

// check asks the running installation's own functional check, which takes no payment and sends no mail.
func (h *Host) check(version string) error {
	if err := h.engine(programIn(releasesDir+"/"+version), serviceUser, nil, nil, "functional-check"); err != nil {
		return fmt.Errorf("the check after starting failed: %w", err)
	}
	return nil
}

func isInstalled() error {
	if installed() == "" {
		return errors.New("SellRight is not installed on this machine")
	}
	_, err := os.Stat(settingsFile)
	return err
}
