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
  };

  config = lib.mkIf cfg.enable {
    # TODO: implement in Task 10
  };
}
