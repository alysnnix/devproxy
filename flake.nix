{
  description = "devproxy — Automatic Docker port conflict resolution";

  inputs = {
    nixpkgs.url = "github:nixos/nixpkgs/nixos-unstable";
  };

  outputs =
    { self, nixpkgs, ... }:
    let
      system = "x86_64-linux";
      pkgs = import nixpkgs { inherit system; };
    in
    {
      packages.${system}.default = pkgs.buildGoModule {
        pname = "devproxy";
        version = "0.1.0";
        src = ./.;
        vendorHash = "sha256-F0dX/bezsAa+4CJLSGtCYU9g9mkribHYMDkH0oGO5VI=";
        subPackages = [ "cmd/devproxy" ];

        meta = {
          description = "Automatic Docker port conflict resolution via per-project loopback IPs";
          mainProgram = "devproxy";
        };
      };

      nixosModules.default = import ./nix/module.nix { inherit self; };

      devShells.${system}.default = pkgs.mkShell {
        packages = with pkgs; [
          go
          gopls
          gotools
        ];
      };
    };
}
