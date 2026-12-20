package commands

import laravel "go.laravel.com"

var All = []laravel.Command{
	&Inspire{},
	&FreellmMigrate{},
	&GollmSetup{},
	&GollmDoctor{},
	&GollmCreateUser{},
	&GollmOrdenAuto{},
	&GollmVersion{},
}
