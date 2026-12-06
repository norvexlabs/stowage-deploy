output "boxes" {
  description = "Root contract rule 4: box name → its box."
  value = {
    app = module.app.box
  }
}
