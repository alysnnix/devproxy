{ self }:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.devproxy;
in
{
  options.services.devproxy = {
    enable = lib.mkEnableOption "devproxy — automatic Docker port conflict resolution";

    isWsl = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = "Whether running under WSL2. Enables systemd-resolved and disables WSL resolv.conf generation.";
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = config.services.resolved.enable;
        message = "devproxy requires systemd-resolved for DNS delegation. Enable services.resolved.enable.";
      }
    ];

    services.resolved = {
      enable = true;
      extraConfig = ''
        DNS=127.0.53.53
        Domains=~localhost
      '';
    };

    # WSL2-specific: prevent WSL from overwriting DNS config
    wsl.wslConf.network.generateResolvConf = lib.mkIf cfg.isWsl false;

    systemd.services.devproxy = {
      description = "devproxy — automatic Docker port conflict resolution";
      wantedBy = [ "multi-user.target" ];
      after = [
        "network.target"
        "docker.service"
      ];
      requires = [ "docker.service" ];

      serviceConfig = {
        ExecStart = "${self.packages.${pkgs.system}.default}/bin/devproxy daemon";
        Restart = "on-failure";
        RestartSec = 5;

        # Capabilities
        AmbientCapabilities = [
          "CAP_NET_ADMIN"
          "CAP_NET_BIND_SERVICE"
        ];
        CapabilityBoundingSet = [
          "CAP_NET_ADMIN"
          "CAP_NET_BIND_SERVICE"
        ];

        # Docker socket access
        SupplementaryGroups = [ "docker" ];

        # Directories
        StateDirectory = "devproxy";
        RuntimeDirectory = "devproxy";

        # Security hardening
        DynamicUser = true;
        ProtectHome = true;
        ProtectSystem = "strict";
        PrivateTmp = true;
        NoNewPrivileges = true;

        # Health check
        ExecStartPost = pkgs.writeShellScript "devproxy-healthcheck" ''
          for i in 1 2 3; do
            if ${self.packages.${pkgs.system}.default}/bin/devproxy status > /dev/null 2>&1; then
              exit 0
            fi
            sleep 1
          done
          echo "devproxy health check failed after 3 attempts"
          exit 1
        '';
      };
    };
  };
}
