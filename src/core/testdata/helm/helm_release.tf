resource "helm_release" "exact" {
  name       = "a"
  repository = "https://charts.example.com"
  chart      = "nginx"
  version    = "1.2.3"
}

resource "helm_release" "range" {
  name       = "b"
  repository = "https://charts.example.com"
  chart      = "redis"
  version    = "~> 1.2"
}

resource "helm_release" "dyn" {
  name       = "c"
  repository = var.repo
  chart      = "dyn"
  version    = "1.0.0"
}

resource "helm_release" "nover" {
  name       = "d"
  repository = "oci://registry.example.com/charts"
  chart      = "app"
}

resource "helm_release" "supp" {
  name       = "e"
  repository = "https://charts.example.com"
  chart      = "supp"
  version    = "1.0.0" # ghat:suppress:reason=ok
}
