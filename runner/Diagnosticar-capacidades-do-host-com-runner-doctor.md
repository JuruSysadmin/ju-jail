---
title: Diagnosticar capacidades do host com runner doctor
type: feature
created: "2026-12-10T19:03:11Z"
modified: "2026-12-10T19:04:43Z"
author: JuruSysadmin
status: delivered
estimate: "3"
started: "2026-12-10T19:03:17Z"
finished: "2026-12-10T19:04:43Z"
delivered: "2026-12-10T19:04:43Z"
---

Como operador, quero executar `runner doctor` para identificar quais pré-requisitos o host oferece.

- Reportar Linux, arquitetura, CPU disponível e memória total.
- Abrir /dev/kvm em leitura e escrita e verificar KVM_GET_API_VERSION.
- Verificar a montagem de cgroups v2, abrir /dev/net/tun e localizar firecracker e jailer no PATH.
- Exibir todos os resultados. Encerrar com código diferente de zero quando um pré-requisito falhar. CPU e memória são informativas.
