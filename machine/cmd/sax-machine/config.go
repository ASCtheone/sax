//go:build darwin

package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/Code-Hex/vz/v4"
)

func buildConfig(o options) (*vz.VirtualMachineConfiguration, error) {
	cmdline := []string{"console=hvc0", "rdinit=/init", "quiet", "loglevel=3", "panic=-1"}
	if arg := o.mounts.cmdlineArg(); arg != "" {
		cmdline = append(cmdline, arg)
	}
	cmdline = append(cmdline, fmt.Sprintf("sax.time=%d", time.Now().Unix()))
	if o.net {
		cmdline = append(cmdline, "sax.net=1")
	}
	if o.docker {
		cmdline = append(cmdline, "sax.docker=1")
	}
	if o.cm {
		cmdline = append(cmdline, "sax.cm=1")
	}
	if o.data != "" {
		if err := ensureDataDisk(o.data, o.dataGiB<<30); err != nil {
			return nil, err
		}
	}
	var rosetta vz.DirectorySharingDeviceConfiguration
	if o.rosetta && (o.cm || o.docker) {
		if rosetta = rosettaShare(); rosetta != nil {
			cmdline = append(cmdline, "sax.rosetta=1") // decided before the boot loader takes the cmdline
		}
	}
	disks, diskArgs := diskLayout(o.image, o.data)
	cmdline = append(cmdline, diskArgs...)
	boot, err := vz.NewLinuxBootLoader(o.kernel,
		vz.WithCommandLine(strings.Join(cmdline, " ")),
		vz.WithInitrd(o.initrd))
	if err != nil {
		return nil, fmt.Errorf("boot loader: %w", err)
	}
	cfg, err := vz.NewVirtualMachineConfiguration(boot, o.cpus, o.memMiB*1024*1024)
	if err != nil {
		return nil, fmt.Errorf("vm config: %w", err)
	}
	if _, err := addPlatform(cfg, o); err != nil {
		return nil, err
	}
	if err := addConsole(cfg, o.console); err != nil {
		return nil, err
	}
	if err := addEntropy(cfg); err != nil {
		return nil, err
	}
	if err := addVsock(cfg); err != nil {
		return nil, err
	}
	shares, err := mountDevices(o.mounts)
	if err != nil {
		return nil, err
	}
	if rosetta != nil {
		shares = append(shares, rosetta)
	}
	if len(shares) > 0 {
		cfg.SetDirectorySharingDevicesVirtualMachineConfiguration(shares)
	}
	if err := addDisks(cfg, disks); err != nil {
		return nil, err
	}
	if o.net {
		if err := addNAT(cfg); err != nil {
			return nil, err
		}
	}
	if ok, err := cfg.Validate(); !ok || err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	return cfg, nil
}

func addConsole(cfg *vz.VirtualMachineConfiguration, path string) error {
	att, err := vz.NewFileSerialPortAttachment(path, false)
	if err != nil {
		return fmt.Errorf("console attachment: %w", err)
	}
	con, err := vz.NewVirtioConsoleDeviceSerialPortConfiguration(att)
	if err != nil {
		return fmt.Errorf("console device: %w", err)
	}
	cfg.SetSerialPortsVirtualMachineConfiguration([]*vz.VirtioConsoleDeviceSerialPortConfiguration{con})
	return nil
}

func addEntropy(cfg *vz.VirtualMachineConfiguration) error {
	e, err := vz.NewVirtioEntropyDeviceConfiguration()
	if err != nil {
		return fmt.Errorf("entropy device: %w", err)
	}
	cfg.SetEntropyDevicesVirtualMachineConfiguration([]*vz.VirtioEntropyDeviceConfiguration{e})
	return nil
}

func addVsock(cfg *vz.VirtualMachineConfiguration) error {
	s, err := vz.NewVirtioSocketDeviceConfiguration()
	if err != nil {
		return fmt.Errorf("vsock device: %w", err)
	}
	cfg.SetSocketDevicesVirtualMachineConfiguration([]vz.SocketDeviceConfiguration{s})
	return nil
}

// mountDevices is one virtio-fs device per mount, tagged ws0, ws1, ...
func mountDevices(mounts mountList) ([]vz.DirectorySharingDeviceConfiguration, error) {
	devs := make([]vz.DirectorySharingDeviceConfiguration, 0, len(mounts))
	for i, m := range mounts {
		shared, err := vz.NewSharedDirectory(m.Host, m.ReadOnly)
		if err != nil {
			return nil, fmt.Errorf("shared dir %s: %w", m.Host, err)
		}
		share, err := vz.NewSingleDirectoryShare(shared)
		if err != nil {
			return nil, fmt.Errorf("dir share %s: %w", m.Host, err)
		}
		fs, err := vz.NewVirtioFileSystemDeviceConfiguration(tag(i))
		if err != nil {
			return nil, fmt.Errorf("virtio-fs device %s: %w", tag(i), err)
		}
		fs.SetDirectoryShare(share)
		devs = append(devs, fs)
	}
	return devs, nil
}

// addNAT adds a virtio-net card on Apple's shared NAT network (DHCP, outbound only).
func addNAT(cfg *vz.VirtualMachineConfiguration) error {
	att, err := vz.NewNATNetworkDeviceAttachment()
	if err != nil {
		return fmt.Errorf("nat attachment: %w", err)
	}
	nic, err := vz.NewVirtioNetworkDeviceConfiguration(att)
	if err != nil {
		return fmt.Errorf("network device: %w", err)
	}
	mac, err := vz.NewRandomLocallyAdministeredMACAddress()
	if err != nil {
		return fmt.Errorf("mac address: %w", err)
	}
	nic.SetMACAddress(mac)
	cfg.SetNetworkDevicesVirtualMachineConfiguration([]*vz.VirtioNetworkDeviceConfiguration{nic})
	return nil
}
